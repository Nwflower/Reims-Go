package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

type localSessionDriver struct {
	*testDriver
	calls int
}

func (d *localSessionDriver) HasActiveSessions() bool { d.calls++; return true }

func TestSessionProbeIncludesLocalAndSidecarDrivers(t *testing.T) {
	reg := plugin.NewRegistry(nil)
	local := &localSessionDriver{testDriver: &testDriver{id: "a.local"}}
	remote := driver.NewSidecarDriver(plugin.GuestDriverContribution{ID: "z.sidecar"}, nil)
	if err := reg.Register(plugin.PluginDef{
		Manifest: plugin.Manifest{ID: "test.sessions", Version: "1.0.0"}, Source: plugin.SourceBuiltin, Desired: true,
		Activate: func(_ context.Context, sc *plugin.Scope) error {
			reg.RegisterGuestDriver(sc, local.ID(), local)
			reg.RegisterGuestDriver(sc, remote.ID(), remote)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	reg.Reconcile(t.Context())
	svc := New(reg, driver.NewRouter(reg, nil), nil)
	if active, err := svc.HasActiveSessions(t.Context()); !active || err == nil {
		t.Fatalf("missing sidecar caller: %t %v", active, err)
	}
	probeErr := errors.New("sidecar unavailable")
	for _, tc := range []struct {
		reply   string
		wantErr bool
	}{
		{`{"active":true}`, false}, {`{"active":false}`, false}, {`{}`, true}, {"", true},
	} {
		svc.WithSidecarCall(func(ctx context.Context, pluginID, method string, params, out any) error {
			if pluginID != "test.sessions" || method != "driver/hasActiveSessions" || params != nil {
				t.Fatal("unexpected sidecar probe")
			}
			if tc.reply == "" {
				return probeErr
			}
			return json.Unmarshal([]byte(tc.reply), out)
		})
		active, err := svc.HasActiveSessions(t.Context())
		if !active || (err != nil) != tc.wantErr {
			t.Fatalf("aggregate %q: %t %v", tc.reply, active, err)
		}
		remoteActive, err := svc.driverActive(t.Context(), remote)
		if (err != nil) != tc.wantErr || remoteActive != (tc.reply == `{"active":true}`) {
			t.Fatalf("remote %q: %t %v", tc.reply, remoteActive, err)
		}
	}
	if local.calls != 5 {
		t.Fatalf("local probe calls %d", local.calls)
	}
}
