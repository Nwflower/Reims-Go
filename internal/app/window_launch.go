package app

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/appwindow"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/uihost"
)

// Only a single-process window needs a fallback when the tray is absent.
func (a *App) afterStartup() {
	a.mu.Lock()
	launch := a.shell.launch
	noTray := a.shell.trayMgr == nil
	a.mu.Unlock()
	if launch.Background && noTray && a.shell.core.EnsureUI == nil {
		a.showMainWindow()
	}
	a.handleWindowArgs(launch, false)
}

// onSecondInstance handles another `reims-go.exe` started while this one runs.
func (a *App) onSecondInstance(data uihost.SecondInstanceEvent) error {
	w, ok := appwindow.ParseWindowArgs(data.Args)
	if !ok {
		// Command-line mode never gets here (it does not take the lock), so
		// this is an argument we don't know: treat it as a plain launch.
		w = appwindow.WindowArgs{}
	}
	return a.handleWindowArgs(w, true)
}

// handleWindowArgs starts the requested VM, or for a plain second launch
// (double-click while running in the tray) brings the window forward. A
// `vm start` handed over from the command line leaves the window as it is.
func (a *App) handleWindowArgs(w appwindow.WindowArgs, secondLaunch bool) (err error) {
	launch := w.StartVM != "" || w.ResumeVM != ""
	if launch && w.StartResult != "" {
		defer func() {
			if err != nil {
				if path := a.startResultPath(w.StartResult); path != "" {
					err = errors.Join(err, appwindow.WriteStartResult(path, err))
				}
			}
		}()
	}
	if w.DataRoot != "" && !dataroot.SamePath(w.DataRoot, a.currentDataRoot()) {
		return fmt.Errorf("desktop is using another data folder")
	}
	if !launch && w.CloseVM == "" {
		if secondLaunch && !w.Background {
			return a.showMainWindow()
		}
		return nil
	}
	// Pin the library across validation, asynchronous launch and close confirmation.
	release, err := a.beginVMStart()
	if err != nil {
		return err
	}
	result := a.startResultPath(w.StartResult)
	if w.DataRoot != "" && !dataroot.SamePath(w.DataRoot, a.currentDataRoot()) || w.StartResult != "" && result == "" {
		release()
		return fmt.Errorf("VM launch does not match the desktop data folder")
	}
	if w.CloseVM != "" {
		go func() { defer release(); a.confirmVMWindowClose(w.CloseVM) }()
		return nil
	}
	name := w.StartVM
	if w.ResumeVM != "" {
		name = w.ResumeVM
	}
	a.emitVMLogForDriver(w.StartDriver, name, "Start requested from the command line")
	go func() {
		defer release()
		key := vmKeyForDriver(w.StartDriver, name)
		capture := a.captureLogs(key)
		var err error
		if w.ResumeVM != "" {
			err = a.resumeVMWithMode(w.StartDriver, name, w.Headless, nil)
		} else {
			err = a.startVMWithMode(w.StartDriver, name, w.Headless, nil)
		}
		lines := a.releaseLogs(key, capture)
		if err != nil && len(lines) > 0 {
			// StartVM's own error is often just "exit status 1"; the reason is
			// in what it logged. The command line has no log panel to look at.
			err = fmt.Errorf("%w\n%s", err, strings.Join(lines, "\n"))
		}
		if result != "" {
			if werr := appwindow.WriteStartResult(result, err); werr != nil {
				a.emitVMLogForDriver(w.StartDriver, name, "Could not report the start result to the command line: "+werr.Error())
			}
		}
	}()
	return nil
}

// logCapture keeps the last few log lines one source emits while it is
// registered, for reporting a failed start back to the command line.
type logCapture struct{ lines []string }

const logCaptureMax = 8

func (c *logCapture) add(line string) {
	c.lines = append(c.lines, line)
	if len(c.lines) > logCaptureMax {
		c.lines = c.lines[len(c.lines)-logCaptureMax:]
	}
}

// captureLogs starts collecting emitLog lines for source.
func (a *App) captureLogs(source string) *logCapture {
	c := &logCapture{}
	a.mu.Lock()
	if a.obs.logCaptures == nil {
		a.obs.logCaptures = make(map[string][]*logCapture)
	}
	a.obs.logCaptures[source] = append(a.obs.logCaptures[source], c)
	a.mu.Unlock()
	return c
}

// releaseLogs stops c and returns what it collected.
func (a *App) releaseLogs(source string, c *logCapture) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	list := a.obs.logCaptures[source]
	for i, cur := range list {
		if cur == c {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(a.obs.logCaptures, source)
	} else {
		a.obs.logCaptures[source] = list
	}
	return c.lines
}

// startResultPath accepts only a result file directly in this data root's
// temp folder named like the ones `vm start` makes, so a launch argument
// can't make Reims-Go overwrite an arbitrary file.
func (a *App) startResultPath(p string) string {
	if p == "" {
		return ""
	}
	a.mu.Lock()
	tmp := a.cfg.TempDir()
	a.mu.Unlock()
	clean := filepath.Clean(p)
	base := filepath.Base(clean)
	if !dataroot.SamePath(filepath.Dir(clean), tmp) ||
		!strings.HasPrefix(base, "cli-start-") || !strings.HasSuffix(base, ".json") {
		return ""
	}
	return clean
}
