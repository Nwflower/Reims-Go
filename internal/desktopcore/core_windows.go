package desktopcore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/Nwflower/reims-go/internal/app"
	"github.com/Nwflower/reims-go/internal/appwindow"
	"github.com/Nwflower/reims-go/internal/corectl"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/tray"
	"github.com/Nwflower/reims-go/internal/uihost"
	"github.com/Nwflower/reims-go/internal/version"
	"golang.org/x/sys/windows"
)

// An empty SecondInstance request means focus. Preserve all launch flags
// (including the result path and driver) for non-interactive VM requests.
func acquire(ctx context.Context, id string, launch appwindow.WindowArgs) (*corectl.InstanceLock, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	for {
		lock, err := corectl.AcquireInstanceLock(id)
		if !errors.Is(err, corectl.ErrAlreadyRunning) {
			return lock, err
		}
		client, err := corectl.Discover(ctx, id)
		if errors.Is(err, corectl.ErrUnavailable) || errors.Is(err, corectl.ErrNotRunning) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(50 * time.Millisecond):
				continue
			}
		}
		if err != nil {
			return nil, err
		}
		defer client.Close()
		if launch.StartVM != "" || launch.ResumeVM != "" || launch.CloseVM != "" || launch.DataRoot != "" {
			if err := dataroot.CheckDesktopRoot(client.Info.DataRoot, launch.DataRoot); err != nil {
				return nil, err
			}
			launch.DataRoot = client.Info.DataRoot
		}
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		windows.NewLazySystemDLL("user32.dll").NewProc("AllowSetForegroundWindow").Call(uintptr(client.Info.PID))
		return nil, client.SecondInstance(ctx, corectl.SecondInstance{Args: launch.Args(), WorkingDirectory: wd})
	}
}

func (m *manager) options() corectl.Options {
	h := m.hooks
	return corectl.Options{
		AppVersion: version.Version, DataRoot: h.DataRoot, NativeActive: h.NativeActive, UIAttached: m.attached,
		Drain: func(ctx context.Context) error {
			drained, err := h.DrainForUpdate()
			if err != nil || drained == nil {
				return err
			}
			select {
			case <-drained:
				return nil
			case <-ctx.Done():
				h.ResumeAfterUpdate()
				return ctx.Err()
			}
		},
		Resume: h.ResumeAfterUpdate, Quit: m.quit,
		SecondInstance: func(ctx context.Context, req corectl.SecondInstance) error {
			if err := m.ctx.Err(); err != nil {
				return err
			}
			w, ok := appwindow.ParseWindowArgs(req.Args)
			if !ok || (w.StartVM != "" || w.ResumeVM != "" || w.CloseVM != "") && !dataroot.SamePath(w.DataRoot, h.DataRoot()) {
				return errors.New("invalid launch or stale desktop data folder")
			}
			return h.OnSecondInstanceLaunch(uihost.SecondInstanceEvent{Args: req.Args, WorkingDirectory: req.WorkingDirectory})
		},
		CloseVM: func(ctx context.Context, name, root string) error {
			if err := m.ctx.Err(); err != nil {
				return err
			}
			if !dataroot.SamePath(root, h.DataRoot()) {
				return errors.New("stale desktop data folder")
			}
			return h.OnSecondInstanceLaunch(uihost.SecondInstanceEvent{Args: appwindow.WindowArgs{CloseVM: name, DataRoot: root}.Args()})
		},
	}
}

// Old Wails clients continue startup when the mutex exists but FindWindowW
// fails. Publish the compatibility target first, then claim their mutex.
// An existing legacy owner always wins, even if takeover failed or was skipped.
func reserveLegacy(id string, focus chan<- struct{}) (func(), error) {
	name := "wails-app-" + id
	closeTarget, err := tray.LegacyTarget(name, focus)
	if err == nil {
		h, e := windows.CreateMutex(nil, false, windows.StringToUTF16Ptr(name+"sim"))
		if e == nil {
			return func() { windows.CloseHandle(h); closeTarget() }, nil
		}
		if h != 0 {
			windows.CloseHandle(h)
		}
		closeTarget()
		err = e
	}
	return nil, fmt.Errorf("cannot start Core while a legacy desktop may be running: %w", err)
}

// Run owns the instance through shutdown. In particular, closing the
// instance releases any committed update's native recovery/session locks.
func Run(id string, icon []byte, launch appwindow.WindowArgs, isolated bool, releaseStartup func()) (result error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var lock *corectl.InstanceLock
	focus := make(chan struct{}, 1)
	if !isolated {
		var err error
		lock, err = acquire(ctx, id, launch)
		if err != nil || lock == nil {
			return err
		}
		defer func() { result = errors.Join(result, lock.Close()) }()
		release, err := reserveLegacy(id, focus)
		if err != nil {
			return err
		}
		defer release()
	}
	a, h := app.New(icon, launch)
	m := newManager(ctx, a, h)
	h.OnStartup(ctx)
	defer h.OnShutdown(ctx)
	defer m.Close()
	if lock != nil {
		if err := lock.Start(m.options()); err != nil {
			return err
		}
	}
	releaseStartup()
	if err := m.start(launch.Background); err != nil {
		// A failed first renderer must not take down an already running Core.
		// The tray and another foreground launch can both retry.
		fmt.Fprintln(os.Stderr, err)
	}
	for {
		select {
		case <-m.ctx.Done():
			return nil
		case <-focus:
			if err := h.OnSecondInstanceLaunch(uihost.SecondInstanceEvent{}); err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
		}
	}
}
