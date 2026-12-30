package console

import (
	"context"
	"testing"

	"github.com/Nwflower/reims-go/internal/service/vmuse"
)

func TestVMUseConsoleSpans(t *testing.T) {
	m := NewManager()
	defer m.Close()
	dir := t.TempDir()
	m.dial = func(context.Context, string) (qmpSession, error) { return &fakeQMPSession{}, nil }
	r := vmuse.NewRecorder(2, true)
	for i := range 2 {
		tr := r.Start("host/console.pointer")
		ctx := vmuse.WithTrace(t.Context(), tr)
		if err := m.MouseMove(ctx, dir, 1, 1, 4, 4); err != nil {
			t.Fatal(err)
		}
		tr.Finish(nil)
		stages := r.Recent(1)[0].StagesUS
		for _, name := range []string{"console.lock_wait", "console.filelock_wait", "console.qmp_exec"} {
			if _, ok := stages[name]; !ok {
				t.Errorf("missing %s in %v", name, stages)
			}
		}
		if _, dialed := stages["console.qmp_dial"]; dialed != (i == 0) {
			t.Fatalf("call %d: unexpected dial timing %v", i, stages)
		}
	}
}
