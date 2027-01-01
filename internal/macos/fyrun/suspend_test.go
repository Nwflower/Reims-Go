package fyrun

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFyRunSuspendTransaction(t *testing.T) {
	for _, test := range []string{"complete", "truncated", "unavailable", "stop failed"} {
		t.Run(test, func(t *testing.T) {
			m := Manager{}
			dir := t.TempDir()
			legacy := filepath.Join(dir, "suspend.vmstate")
			if err := os.WriteFile(legacy, []byte("legacy"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(dir, "suspended"), 0700); err != nil {
				t.Fatal(err)
			}
			var calls []string
			rpc := func(_ context.Context, endpoint, method string, params any) (json.RawMessage, error) {
				calls = append(calls, method)
				if endpoint != "test" {
					t.Fatal(endpoint)
				}
				if method != "vm.snapshot.save" {
					return nil, nil
				}
				path := params.(map[string]string)["path"]
				if path != filepath.Join(dir, "fyrun.vmstate") {
					t.Fatal(path)
				}
				if test == "unavailable" {
					return nil, errors.New("unsupported")
				}
				if err := os.WriteFile(path, []byte("snapshot"), 0600); err != nil {
					t.Fatal(err)
				}
				if test == "truncated" {
					return []byte(`{"bytes":42}`), nil
				}
				return []byte(`{"bytes":8}`), nil
			}
			info, err := m.savePaused(t.Context(), dir, RuntimeState{Endpoint: "test", Headless: true}, rpc, func() error {
				calls = append(calls, "stop")
				if path, err := m.ResumeStatePath(dir); err != nil || path == "" {
					t.Fatalf("not committed before shutdown: %s %v", path, err)
				}
				if test == "stop failed" {
					return errors.New(test)
				}
				return nil
			})
			if (err == nil) != (test == "complete") {
				t.Fatalf("save error %v", err)
			}
			if test == "complete" && (info.VMStateSize != 8 || !info.Headless) {
				t.Fatal(info)
			}
			saved, err := m.InspectSuspendState(dir)
			if err != nil {
				t.Fatal(err)
			}
			if test == "complete" || test == "stop failed" {
				if saved == nil || strings.Join(calls, ",") != "vm_pause,vm.snapshot.save,stop" {
					t.Fatalf("saved=%v calls=%v", saved, calls)
				}
				if err := os.Truncate(filepath.Join(dir, suspendImage), 3); err != nil {
					t.Fatal(err)
				}
				if _, err := m.ResumeStatePath(dir); err == nil {
					t.Fatal("accepted truncated state")
				}
			} else if saved != nil || strings.Join(calls, ",") != "vm_pause,vm.snapshot.save,vm_resume" {
				t.Fatalf("failed save: %v %v", saved, calls)
			}
			if err = m.DiscardSuspendState(dir); err != nil {
				t.Fatal(err)
			}
			if p, err := m.ResumeStatePath(dir); err != nil || p != "" {
				t.Fatalf("after discard: %s %v", p, err)
			}
			if raw, err := os.ReadFile(legacy); err != nil || string(raw) != "legacy" {
				t.Fatal("legacy image changed")
			}
			if _, err := os.Stat(filepath.Join(dir, "suspended")); err != nil {
				t.Fatal(err)
			}
		})
	}
}
