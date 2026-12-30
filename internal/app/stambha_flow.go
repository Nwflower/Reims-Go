package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
)

// ApplyARMNetwork targets the driver explicitly: x86 and ARM guests may share a name.
func (a *App) ApplyARMNetwork(name, uplink string) (err error) {
	svc, release, err := a.beginVMMutation()
	if err != nil {
		return err
	}
	defer release()
	defer a.localizeNetworkError(&err)
	ref := driver.NewVMRef(driver.BuiltinStambhaDriverID, name)
	return svc.Set(a.baseCtx(), ref, map[string]any{"bridge_uplink": uplink}, io.Discard, io.Discard)
}

func (a *App) currentInstallLocale() i18n.Locale {
	a.mu.Lock()
	var loc i18n.Locale
	if a.cfg != nil {
		loc = a.cfg.Locale
	}
	a.mu.Unlock()
	return i18n.EffectiveLocale(loc)
}

func localizedInstallSummary(loc i18n.Locale, text plugin.LocalizedText) string {
	if loc == i18n.ZhCN && strings.TrimSpace(text.ZhCN) != "" {
		return strings.TrimSpace(text.ZhCN)
	}
	if strings.TrimSpace(text.EnUS) != "" {
		return strings.TrimSpace(text.EnUS)
	}
	return strings.TrimSpace(text.ZhCN)
}

func formatInstallSupervisorLogLine(p driver.InstallProgress, summary string) string {
	text := strings.TrimSpace(summary)
	if text == "" {
		text = strings.TrimSpace(p.Stage)
	}
	if step := strings.TrimSpace(p.Step); step != "" && !strings.Contains(text, step) {
		if text != "" {
			text = text + " (" + step + ")"
		} else {
			text = step
		}
	}
	if text == "" {
		return ""
	}
	if p.Percent >= 0 && p.Percent <= 100 {
		return fmt.Sprintf("Install [%d%%]: %s", p.Percent, text)
	}
	return "Install: " + text
}

// installSupervisedElsewhereFor is how long the poller leaves a VM to the
// process that already follows its installation before it looks again.
const installSupervisedElsewhereFor = 5 * time.Minute

func (v *vmInventoryController) installNow() time.Time {
	if v.installClock != nil {
		return v.installClock()
	}
	return time.Now()
}

func (a *App) cancelInstallSupervisor(key string) {
	a.mu.Lock()
	if entry, ok := a.vm.installSupervisors[key]; ok {
		entry.cancel()
		delete(a.vm.installSupervisors, key)
	}
	delete(a.vm.installSupervisedElsewhere, key)
	a.mu.Unlock()
}

func (a *App) ensureInstallSupervisorWithMode(vm driver.VMInfo, headless bool) {
	superviseInstall(a, vm, headless, nil)
}

func superviseInstall(a *App, vm driver.VMInfo, headless bool, idle *vmsvc.IdleProfiles) {
	ref := vm.Ref()
	if ref.Name == "" {
		return
	}
	vm.DriverID = ref.DriverID
	sup, ok := a.driverFor(vm).(driver.InstallSupervisor)
	if !ok || sup == nil {
		return
	}
	key := ref.Key()

	a.mu.Lock()
	_, exists := a.vm.installSupervisors[key]
	elsewhereAt, elsewhere := a.vm.installSupervisedElsewhere[key]
	a.mu.Unlock()
	if exists || (elsewhere && a.vm.installNow().Sub(elsewhereAt) < installSupervisedElsewhereFor) {
		return
	}

	if !idle.NeedsContinuation(vm, sup) {
		return
	}

	baseCtx := a.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	supCtx, cancel := context.WithCancel(baseCtx)

	a.mu.Lock()
	_, exists = a.vm.installSupervisors[key]
	elsewhereAt, elsewhere = a.vm.installSupervisedElsewhere[key]
	if exists || (elsewhere && a.vm.installNow().Sub(elsewhereAt) < installSupervisedElsewhereFor) {
		a.mu.Unlock()
		cancel()
		return
	}
	if a.vm.installSupervisors == nil {
		a.vm.installSupervisors = make(map[string]rebootWatcherEntry)
	}
	if a.vm.installSupervisedElsewhere == nil {
		a.vm.installSupervisedElsewhere = make(map[string]time.Time)
	}
	delete(a.vm.installSupervisedElsewhere, key)
	a.vm.nextWatcherID++
	myID := a.vm.nextWatcherID
	a.vm.installSupervisors[key] = rebootWatcherEntry{id: myID, cancel: cancel}
	a.mu.Unlock()

	go func() {
		removeEntry := func() {
			cancel()
			a.mu.Lock()
			if cur, ok := a.vm.installSupervisors[key]; ok && cur.id == myID {
				delete(a.vm.installSupervisors, key)
			}
			a.mu.Unlock()
		}
		defer removeEntry()

		var (
			havePrev    bool
			lastStep    string
			lastPercent int
			lastSummary string
			seenLines   = make(map[string]bool)
		)

		opts := driver.SuperviseOptions{
			StartNext: func(ctx context.Context) error {
				started, err := a.startWatchedVM(ctx, myID, ref, true, headless)
				if err == nil && !started {
					return context.Canceled
				}
				return err
			},
			OnUpdate: func(u driver.InstallUpdate) {
				summary := localizedInstallSummary(a.currentInstallLocale(), u.Progress.Summary)
				if !havePrev || u.Progress.Step != lastStep || u.Progress.Percent != lastPercent || summary != lastSummary {
					havePrev = true
					lastStep = u.Progress.Step
					lastPercent = u.Progress.Percent
					lastSummary = summary
					if line := formatInstallSupervisorLogLine(u.Progress, summary); line != "" && !seenLines[line] {
						seenLines[line] = true
						a.emitVMLogForDriver(ref.DriverID, ref.Name, line)
					}
				}
				a.wakePoll()
				a.emitStateChangedScope("vm")
			},
		}

		err := sup.SuperviseInstall(supCtx, ref.Name, opts)
		switch {
		case err == nil:
			removeEntry()
			a.wakePoll()
			a.emitStateChangedScope("vm")
		case errors.Is(err, driver.ErrAlreadySupervised):
			a.mu.Lock()
			if a.vm.installSupervisedElsewhere == nil {
				a.vm.installSupervisedElsewhere = make(map[string]time.Time)
			}
			a.vm.installSupervisedElsewhere[key] = a.vm.installNow()
			a.mu.Unlock()
			a.emitVMLogForDriver(ref.DriverID, ref.Name, "Install supervisor already running in another process for "+ref.Name)
			removeEntry()
		case supCtx.Err() != nil && errors.Is(err, supCtx.Err()):
			removeEntry()
		default:
			a.emitVMLogForDriver(ref.DriverID, ref.Name, "Install error: "+err.Error())
			removeEntry()
			a.wakePoll()
			a.emitStateChangedScope("vm")
		}
	}()
}
