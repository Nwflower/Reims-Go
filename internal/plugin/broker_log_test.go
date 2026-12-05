package plugin

import (
	"os"
	"strings"
	"testing"
)

func TestAuditMirrorsPluginOutputToAppLog(t *testing.T) {
	layout := NewPluginsLayout(t.TempDir())
	broker := NewBroker(layout, nil, func(s string) string { return strings.ReplaceAll(s, "secret", "***") })
	var got []string
	broker.SetLogger(func(source, line string) { got = append(got, source+" "+line) })

	broker.Audit("vendor.demo", "STDERR", "secret one\r\n12:00:00 [host] two")
	broker.Audit("vendor.demo", "HOST_API", "host/vm.list")

	want := "plugin:vendor.demo [STDERR] *** one 12:00:00 [host] two"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("app log = %q, want only %q", got, want)
	}
	file, err := os.ReadFile(layout.LogPath("vendor.demo"))
	if err != nil || !strings.Contains(string(file), "host/vm.list") {
		t.Fatalf("audit file must keep routine entries: %q, %v", file, err)
	}

	for range 2 * hostCallsPerSecond {
		broker.Audit("vendor.demo", "STDERR", "spam")
	}
	if len(got) >= 2*hostCallsPerSecond {
		t.Fatalf("%d lines reached the app log; spam must be limited", len(got))
	}
}
