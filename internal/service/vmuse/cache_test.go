package vmuse

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/contracts/driver"
)

func fixture(t testing.TB) driver.VMListItem {
	t.Helper()
	pid := os.Getpid()
	row := driver.VMListItem{Name: "demo", DriverID: "local", State: "running", Dir: t.TempDir(), PID: &pid, Phase: "normal"}
	if err := os.WriteFile(filepath.Join(row.Dir, "vm.toml"), []byte("v1"), 0600); err != nil {
		t.Fatal(err)
	}
	return row
}
func TestResolveFences(t *testing.T) {
	row := fixture(t)
	var c Cache
	var loads atomic.Int32
	var current atomic.Bool
	current.Store(true)
	load := func() (int32, error) { return loads.Add(1), nil }
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			n, b, err := Resolve(t.Context(), &c, "local:demo", row, Scope{}, current.Load, load)
			if err != nil || n != 1 || b.Token == "" {
				t.Error(n, b.Token, err)
			}
		})
	}
	wg.Wait()
	if err := os.WriteFile(filepath.Join(row.Dir, "vm.toml"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	for i, scope := range []Scope{{}, {ConsoleGen: 1}, {Runtime: "updated"}} {
		n, b, err := Resolve(t.Context(), &c, "local:demo", row, scope, current.Load, load)
		if err != nil || n != int32(i+2) {
			t.Fatal(n, err)
		}
		b.Process.CreateTime100ns++
		if b.Process.Check() == nil {
			t.Fatal("reused PID accepted")
		}
	}
	_, _, err := Resolve(t.Context(), &c, "local:demo", row, Scope{Revision: 1}, current.Load, func() (int32, error) { current.Store(false); return 99, nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if c.Canonical("DEMO", []driver.VMListItem{row}, 1) != "local:demo" || c.Canonical("demo", []driver.VMListItem{row, row}, 2) != "" || c.Canonical("demo", []driver.VMListItem{row}, 1) != "" {
		t.Fatal("ambiguous or late alias")
	}
}
func BenchmarkResolve(b *testing.B) {
	row := fixture(b)
	for _, cold := range []bool{false, true} {
		name := "hit"
		if cold {
			name = "fallback_Show200ms"
		}
		b.Run(name, func(b *testing.B) {
			var c Cache
			scope := Scope{}
			load := func() (string, error) { time.Sleep(200 * time.Millisecond); return "metadata", nil }
			current := func() bool { return true }
			if _, _, err := Resolve(b.Context(), &c, "local:demo", row, scope, current, load); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if cold {
					scope.ConsoleGen++
				}
				if _, _, err := Resolve(b.Context(), &c, "local:demo", row, scope, current, load); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
