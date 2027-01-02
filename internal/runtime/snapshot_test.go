package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
)

func installSnapshotFixture(t testing.TB, cfg *config.Config, id string) {
	t.Helper()
	dir := filepath.Join(cfg.RuntimesDir(), id)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	m := Manifest{Commit: filepath.Base(id), SHA256: map[string]string{}, Capabilities: []string{"display-fixed-mode"}}
	for i := range 64 {
		m.SHA256[fmt.Sprintf("bin/%d.dll", i)] = strings.Repeat("a", 64)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0644); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotSelection(t *testing.T) {
	cfg := &config.Config{DataRoot: t.TempDir()}
	check := func(selected string, count int, want string) {
		t.Helper()
		cfg.ActiveRuntime = selected
		got, err := LoadSnapshot(cfg)
		if err != nil || len(got.Installed) != count {
			t.Fatalf("selection %q: %d installs, err %v", selected, len(got.Installed), err)
		}
		list, listErr := List(cfg)
		active, activeErr := ResolveActive(cfg)
		if listErr != nil || !reflect.DeepEqual(list, got.Installed) || !reflect.DeepEqual(active, got.Active) ||
			(want == "" && !errors.Is(activeErr, ErrNoActiveRuntime)) ||
			(want != "" && (activeErr != nil || active == nil || active.Commit != want)) {
			t.Fatalf("selection %q: active %v, want %q, errors %v, %v", selected, active, want, listErr, activeErr)
		}
	}
	check("", 0, "")
	installSnapshotFixture(t, cfg, "abc1234")
	installSnapshotFixture(t, cfg, "custom/abc1234")
	check("", 2, "abc1234")
	check("abc1234-wire2", 2, "")
	installSnapshotFixture(t, cfg, "abc5678")
	check("", 3, "")
	check(DefaultKind+"/abc5678", 3, "abc5678")
	installSnapshotFixture(t, cfg, stockWire2Commit[:7])
	cfg.ActiveRuntime = stockWire2Commit[:7]
	if s, err := LoadSnapshot(cfg); err == nil || s.Active != nil || len(s.Installed) != 4 {
		t.Fatalf("invalid stock selection: %d installs, active %v, err %v", len(s.Installed), s.Active, err)
	}
}

func BenchmarkSnapshot20(b *testing.B) {
	cfg := &config.Config{DataRoot: b.TempDir(), ActiveRuntime: "runtime-1"}
	for i := range 20 {
		installSnapshotFixture(b, cfg, fmt.Sprintf("runtime-%d", i))
	}
	for _, legacy := range []bool{true, false} {
		name := "Snapshot"
		if legacy {
			name = "LegacyListAndResolve"
		}
		b.Run(name, func(b *testing.B) {
			var reads, parses int
			read := func(path string) (Manifest, error) {
				reads++
				raw, err := os.ReadFile(path)
				if err != nil {
					return Manifest{}, err
				}
				parses++
				if !legacy {
					return decodeManifest(raw)
				}
				// Reproduce the old full-document key check on identical bytes.
				var m Manifest
				raw = []byte(strings.TrimPrefix(string(raw), "\uFEFF"))
				if err = json.Unmarshal(raw, &m); err != nil {
					return m, err
				}
				parses++
				var keys map[string]json.RawMessage
				err = json.Unmarshal(raw, &keys)
				if _, ok := keys["capabilities"]; !ok {
					m.Capabilities = legacyCapabilities(m)
				}
				return m, err
			}
			b.ReportAllocs()
			for b.Loop() {
				if legacy {
					state, _ := LoadMultiKindState(cfg)
					list, err := scanInstalled(cfg, nil, state, read)
					if err != nil || len(list) != 20 {
						b.Fatal(err)
					}
				}
				s, err := loadSnapshot(cfg, read)
				if err != nil || s.Active == nil || s.Active.Commit != cfg.ActiveRuntime || len(s.Installed) != 20 {
					b.Fatal("snapshot", err)
				}
			}
			b.ReportMetric(float64(reads)/float64(b.N), "reads/op")
			b.ReportMetric(float64(parses)/float64(b.N), "parses/op")
		})
	}
}
