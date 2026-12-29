package drivertest

import (
	"testing"

	"github.com/Nwflower/reims-go/pkg/pluginproto"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func TestSidecarNegotiationAndPermissions(t *testing.T) {
	for _, tc := range []struct {
		peer   string
		accept bool
	}{{pluginsdk.PluginAPIVersion, true}, {"1.0.0", true}, {"", false}, {"2.0.0", false}, {"bogus", false}} {
		if err := pluginproto.CheckPluginAPI(pluginsdk.PluginAPIVersion, tc.peer); (err == nil) != tc.accept {
			t.Errorf("peer %q: %v", tc.peer, err)
		}
	}
	info := pluginsdk.InitInfo{Features: pluginproto.Features()}
	if info.HasFeature("future.unknown") || !info.HasFeature("host.vm.spawn.ref") {
		t.Fatal("capability negotiation")
	}
	h := sidecarHost{cfg: SidecarConfig{Permissions: []string{"device:net"}}}
	for _, method := range []string{"host/unknown", "host/notify", "host/vm.spawn"} {
		if _, err := h.hostAPI(method, nil); err == nil {
			t.Errorf("accepted %s", method)
		}
	}
	h.cfg.Permissions = []string{"ui:notify"}
	if _, err := h.hostAPI("host/notify", nil); err != nil {
		t.Fatal(err)
	}
}
