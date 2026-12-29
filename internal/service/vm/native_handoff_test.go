package vm

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/lifecycle"
	"github.com/Nwflower/reims-go/internal/nativemode/handoff"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func newLifecycleForHandoffTest(t *testing.T, drv driver.Driver) *lifecycle.Service {
	t.Helper()
	reg := plugin.NewRegistry(nil)
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: drv.ID() + ".plugin", Version: "1.0.0"},
		Source:   plugin.SourceBuiltin,
		Desired:  true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, drv.ID(), drv)
			return nil
		},
	}); err != nil {
		t.Fatalf("register driver: %v", err)
	}
	reg.Reconcile(context.Background())
	router := driver.NewRouter(reg, nil)
	return lifecycle.New(reg, router, nil)
}

type fakeFullDriver struct {
	id      string
	vms     []driver.VMInfo
	listErr error
	driver.Driver
}

func (d *fakeFullDriver) ID() string                        { return d.id }
func (d *fakeFullDriver) DisplayName() plugin.LocalizedText { return plugin.LocalizedText{} }
func (d *fakeFullDriver) RuntimeKind() string               { return "" }
func (d *fakeFullDriver) RuntimeAPIRange() string           { return "" }
func (d *fakeFullDriver) Capabilities() []string            { return nil }
func (d *fakeFullDriver) List(context.Context) ([]driver.VMInfo, error) {
	return d.vms, d.listErr
}

func TestNativeHandoffServiceEndToEndOverlayAckAndFailClosed(t *testing.T) {
	drv := &fakeFullDriver{
		id:  "test.driver.vmm",
		vms: []driver.VMInfo{{DriverID: "test.driver.vmm", Name: "vm-1", State: "stopped"}},
	}
	lc := newLifecycleForHandoffTest(t, drv)
	gate := &handoff.LaunchGate{}
	svc := NewNativeHandoffService(gate, lc)
	root := t.TempDir()

	// 1. Clean handoff: receives --handoff-ack-pipe / --handoff-ack-ticket, sends overlay_ready, commits quit!
	var quitCommitted bool
	var receivedProof string
	err := svc.HandoffToNativeAgent(context.Background(), NativeHandoffRequest{
		DataRoot:         root,
		AgentExe:         "reims-native-agent.exe",
		VMMExe:           "reims-vmm.exe",
		ConfigPath:       "reims-vmm.json",
		OverlayAckWait:   3 * time.Second,
		CheckIndependent: func(context.Context) error { return nil },
		SpawnAgent: func(_ string, args []string, _ string) (*prociso.ManagedProcess, error) {
			var pipeEp, tok string
			for i := 0; i < len(args)-1; i++ {
				switch args[i] {
				case "--handoff-proof":
					receivedProof = args[i+1]
				case "--handoff-ack-pipe":
					pipeEp = args[i+1]
				case "--handoff-ack-ticket":
					tok = args[i+1]
				}
			}
			go func() {
				c, dErr := prociso.DialLocalIPC(pipeEp, tok)
				if dErr == nil {
					_ = c.Call("overlay_ready", nil, nil)
					_ = c.Close()
				}
			}()
			return nil, nil
		},
		CommitShellQuit: func() error {
			quitCommitted = true
			return nil
		},
	})
	if err != nil || !quitCommitted || receivedProof == "" {
		t.Fatalf("clean handoff = (err=%v, quit=%v, proof=%q)", err, quitCommitted, receivedProof)
	}
	if _, err := handoff.ConsumeHandoffProof(receivedProof, root); err != nil {
		t.Fatalf("proof emitted by NativeHandoffService should be consumable: %v", err)
	}

	// 2. Driver list error through real lifecycle.Service MUST fail closed!
	drv.listErr = errors.New("sidecar disconnected")
	gate2 := &handoff.LaunchGate{}
	svc2 := NewNativeHandoffService(gate2, lc)
	err = svc2.HandoffToNativeAgent(context.Background(), NativeHandoffRequest{
		DataRoot:         root,
		AgentExe:         "reims-native-agent.exe",
		VMMExe:           "reims-vmm.exe",
		ConfigPath:       "reims-vmm.json",
		CheckIndependent: func(context.Context) error { return nil },
		CommitShellQuit:  func() error { return nil },
	})
	if !errors.Is(err, handoff.ErrDriverEnumerationUnknown) {
		t.Fatalf("driver list error = %v, want ErrDriverEnumerationUnknown", err)
	}
}
