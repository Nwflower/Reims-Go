package processid

import (
	"strings"
	"testing"
)

func TestLinuxIdentityRequiresKnownBootAndRawTicks(t *testing.T) {
	id, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	if id.Format != "linux-proc-ticks-v1" || id.StartTicks == 0 || id.BootID == "" {
		t.Fatal(id)
	}
	if ok, err := id.Alive(); !ok || err != nil {
		t.Fatal(ok, err)
	}
	for _, invalid := range []Identity{
		{PID: id.PID, CreateTime100ns: id.CreateTime100ns},
		{PID: id.PID, CreateTime100ns: id.CreateTime100ns, Format: "future", StartTicks: id.StartTicks, BootID: id.BootID},
		{PID: id.PID, CreateTime100ns: id.CreateTime100ns, Format: id.Format, StartTicks: id.StartTicks, BootID: "unknown"},
	} {
		if _, err := invalid.Alive(); err == nil {
			t.Fatal("unverified lease eligible for cleanup", invalid)
		}
	}
	other := id
	other.BootID = strings.Repeat("0", 8) + id.BootID[8:]
	if other.BootID == id.BootID {
		other.BootID = "ffffffff" + other.BootID[8:]
	}
	if ok, err := other.Alive(); ok || err != nil {
		t.Fatal("old boot", ok, err)
	}
}
