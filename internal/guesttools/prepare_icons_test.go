package guesttools

import (
	"os/exec"
	"strings"
	"testing"
)

func TestIconPreparationUsesOneBoundedWorker(t *testing.T) {
	body := string(GuestAgentScript())
	worker := normalizeLF(rawPrepareIcons)
	if worker == "" || strings.Count(body, worker) != 1 ||
		!strings.Contains(body, "<<'REIMS_ICONS' &\n"+worker) ||
		!strings.Contains(body, "alarm 22; exec @ARGV") {
		t.Fatal("missing bounded icon worker or incorrect heredoc")
	}
	if strings.Index(body, worker) >= strings.LastIndex(body, "\nwhile :; do") {
		t.Fatal("icon worker belongs outside the recurring guest tools loop")
	}
}

func TestIconPreparationPolicies(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is unavailable")
	}
	cmd := exec.Command(node, "testdata/prepare_icons.cjs", "scripts/prepare_icons.js")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("icon preparation: %v\n%s", err, out)
	}
}
