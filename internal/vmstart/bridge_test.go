package vmstart

import (
	"context"
	"errors"
	"testing"
)

func TestPrepareFyRunRequiresUnambiguousLauncher(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, req := range []BridgeRequest{
		{VMDir: "vm", QEMUPath: "qemu"},
		{FyRunPath: "fyrun"},
		{VMDir: "vm", FyRunPath: "fyrun", QEMUPath: "qemu"},
		{VMDir: "vm", FyRunPath: "fyrun", SocketPath: "legacy.net"},
	} {
		b, endpoint, err := req.PrepareFyRun(canceled)
		if b != nil || endpoint != "" || err == nil || errors.Is(err, context.Canceled) {
			t.Fatalf("invalid bridge request %+v produced %v, %q, %v", req, b, endpoint, err)
		}
	}
	req := BridgeRequest{VMDir: "vm", FyRunPath: "fyrun"}
	if _, _, err := req.PrepareFyRun(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation before acquiring uplink: %v", err)
	}
}
