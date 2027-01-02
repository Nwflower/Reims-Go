package app

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
)

type waitingStopDriver struct {
	*appSecondDriver
	waiting, forced chan struct{}
	release         chan struct{}
}

func (d *waitingStopDriver) List(ctx context.Context) ([]driver.VMInfo, error) {
	select {
	case <-d.forced:
		return nil, nil
	default:
		return d.appSecondDriver.List(ctx)
	}
}

func (d *waitingStopDriver) Stop(ctx context.Context, name string, force bool, _, _ io.Writer) error {
	if name == "other" {
		return nil
	}
	if force {
		close(d.forced)
		return nil
	}
	close(d.waiting)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-d.release:
		return nil
	}
}

func TestForcePreemptsShutdownAndRestart(t *testing.T) {
	for _, id := range []string{driver.BuiltinReimsMacOSDriverID, driver.BuiltinFyRunArm64DriverID} {
		actions := []string{"stop", "restart", "quit"}
		if id == driver.BuiltinReimsMacOSDriverID {
			actions = append(actions, "restartWithGrace")
		}
		for _, action := range actions {
			t.Run(id+"/"+action, func(t *testing.T) {
				d := &waitingStopDriver{appSecondDriver: &appSecondDriver{id: id, vms: []driver.VMInfo{
					{DriverID: id, Name: "mac", Directory: t.TempDir(), State: "running"},
					{DriverID: id, Name: "other", Directory: t.TempDir(), State: "stopped"},
				}}, waiting: make(chan struct{}), forced: make(chan struct{}), release: make(chan struct{})}
				a := newDisplayTestApp(t, d)
				a.cfg.DataRoot = t.TempDir()
				a.vm.transitions = map[string]string{}
				a.shell.core.Quit = func() {}
				defer close(d.release)
				done := make(chan error, 1)
				go func() {
					switch action {
					case "restart":
						done <- a.RestartVM(id, "mac")
					case "restartWithGrace":
						_, err := a.restartMacOSVMWithGrace(t.Context(), "mac", 10*time.Second)
						done <- err
					default:
						done <- a.StopVM(id, "mac", false)
					}
				}()
				select {
				case <-d.waiting:
				case err := <-done:
					t.Fatalf("shutdown not issued: %v", err)
				case <-time.After(2 * time.Second):
					t.Fatal("no shutdown")
				}
				if err := a.StopVM(id, "other", true); err != nil {
					t.Fatal(err)
				}
				select {
				case <-done:
					t.Fatal("cancelled a different VM")
				default:
				}
				forced := make(chan error, 1)
				go func() {
					if action == "quit" {
						forced <- a.ForceQuitApp()
					} else {
						forced <- a.StopVM(id, "mac", true)
					}
				}()
				select {
				case err := <-forced:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(time.Second):
					t.Fatal("force blocked behind graceful stop")
				}
				select {
				case <-d.forced:
				default:
					t.Fatal("missing force")
				}
				select {
				case err := <-done:
					if action != "restart" && action != "restartWithGrace" && err != nil {
						t.Fatal(err)
					}
				case <-time.After(time.Second):
					t.Fatal("shutdown wait not cancelled")
				}
				if d.starts != 0 {
					t.Fatal("restarted after force stop")
				}
			})
		}
	}
}
