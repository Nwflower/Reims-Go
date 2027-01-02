package fyrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const (
	suspendImage  = "fyrun.vmstate"
	suspendMarker = "fyrun-suspend.json"
)

type SuspendInfo struct {
	CreatedAt   string `json:"created_at"`
	VMStateSize int64  `json:"vmstate_size"`
	Headless    bool   `json:"headless"`
}

// InspectSuspendState distinguishes a cold boot from a damaged or incomplete
// snapshot. Never silently boot from disk when either artifact is present.
func (Manager) InspectSuspendState(dir string) (*SuspendInfo, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("missing FyRun VM directory")
	}
	path := filepath.Join(dir, suspendMarker)
	image, ie := os.Lstat(filepath.Join(dir, suspendImage))
	marker, me := os.Lstat(path)
	if errors.Is(ie, os.ErrNotExist) && errors.Is(me, os.ErrNotExist) {
		return nil, nil
	}
	if ie != nil || me != nil {
		return nil, fmt.Errorf("incomplete FyRun suspend state: %w", errors.Join(ie, me))
	}
	if !marker.Mode().IsRegular() || marker.Size() > 4096 || !image.Mode().IsRegular() || image.Size() <= 0 {
		return nil, errors.New("invalid FyRun suspend artifacts")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var info SuspendInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, err
	}
	if _, err := time.Parse(time.RFC3339Nano, info.CreatedAt); err != nil || info.VMStateSize != image.Size() {
		return nil, errors.New("FyRun suspend metadata does not match snapshot")
	}
	return &info, nil
}

func (m Manager) ResumeStatePath(dir string) (string, error) {
	info, err := m.InspectSuspendState(dir)
	if err != nil || info == nil {
		return "", err
	}
	return filepath.Join(dir, suspendImage), nil
}

// DiscardSuspendState removes only FyRun artifacts, including incomplete pairs.
func (Manager) DiscardSuspendState(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("missing FyRun VM directory")
	}
	for _, file := range []string{suspendMarker, suspendImage} {
		path := filepath.Join(dir, file)
		st, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !st.Mode().IsRegular() {
			return fmt.Errorf("unexpected FyRun suspend artifact %s", path)
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return nil
}

// SuspendVM runs under the driver's per-VM operation lock. A failed save
// resumes the guest, while a committed snapshot must stay paused until exit.
func (m Manager) SuspendVM(ctx context.Context, dir string) (*SuspendInfo, error) {
	st, ok := m.InspectRunning(dir)
	if !ok || st.CreatedAt <= 0 || st.Endpoint != ControlEndpoint(dir) {
		return nil, errors.New("no verified FyRun VM to suspend")
	}
	// Recheck on the live process before pausing. CLI and automation may never
	// have requested inventory, or may have seen a previous process.
	if !RunningSuspendSupported(ctx, st.Endpoint) {
		loc := i18n.Locale("")
		if m.Config != nil {
			loc = m.Config.Locale
		}
		return nil, i18n.NewCodedError(i18n.EffectiveLocale(loc), "E_FYRUN_SUSPEND_UNSUPPORTED", "suspendGPUUnavailable", nil, nil)
	}
	return m.savePaused(ctx, dir, st, callRPC, func() error {
		stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		return m.StopVM(stop, dir, true, 5*time.Second)
	})
}

type suspendRPC func(context.Context, string, string, any) (json.RawMessage, error)

func (m Manager) savePaused(ctx context.Context, dir string, st RuntimeState, rpc suspendRPC, stop func() error) (info *SuspendInfo, err error) {
	if prev, err := m.InspectSuspendState(dir); err != nil {
		return nil, err
	} else if prev != nil {
		return nil, errors.New("FyRun snapshot already exists")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if _, err = rpc(ctx, st.Endpoint, "vm_pause", nil); err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if committed {
			return
		}
		undo, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, resumeErr := rpc(undo, st.Endpoint, "vm_resume", nil)
		err = errors.Join(err, resumeErr, m.DiscardSuspendState(dir))
	}()
	path := filepath.Join(dir, suspendImage)
	raw, err := rpc(ctx, st.Endpoint, "vm.snapshot.save", map[string]string{"path": path})
	if errors.Is(err, errRPCUnsupported) {
		locale := i18n.Locale("")
		if m.Config != nil {
			locale = m.Config.Locale
		}
		return nil, i18n.NewCodedError(i18n.EffectiveLocale(locale), "E_FYRUN_SUSPEND_UNSUPPORTED", "runtime.fyrun_suspend_unsupported", nil, err)
	}
	if err != nil {
		return nil, err
	}
	var result struct {
		Bytes int64 `json:"bytes"`
	}
	image, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(raw, &result) != nil || !image.Mode().IsRegular() || image.Size() <= 0 || image.Size() != result.Bytes {
		return nil, errors.New("FyRun snapshot size verification failed")
	}
	info = &SuspendInfo{CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), VMStateSize: image.Size(), Headless: st.Headless}
	if err = atomicfile.WriteJSON(filepath.Join(dir, suspendMarker), info, 0600); err != nil {
		return nil, err
	}
	committed = true
	if err = stop(); err != nil {
		return nil, fmt.Errorf("FyRun snapshot saved but guest did not stop: %w", err)
	}
	return info, nil
}
