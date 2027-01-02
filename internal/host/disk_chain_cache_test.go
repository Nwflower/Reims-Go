package host

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func chainFixture(t testing.TB, count int) (string, string, string) {
	t.Helper()
	root := t.TempDir()
	t.Cleanup(func() { InvalidateVMDiskChains(root) })
	dir := filepath.Join(root, "data", "reims-ctl", "vms")
	parent := filepath.Join(root, "shared.qcow2")
	writeTestQCOW2(t, filepath.Join(root, "base.qcow2"), "")
	writeTestQCOW2(t, parent, "base.qcow2")
	for i := range count {
		writeTestQCOW2(t, filepath.Join(dir, fmt.Sprintf("vm%03d", i), "disk.qcow2"), parent)
	}
	return root, dir, parent
}

func TestChainCacheDependencies(t *testing.T) {
	root, dir, parent := chainFixture(t, 2)
	opens := 0
	read := func(path string) (string, bool, error) {
		opens++
		return ReadQCOW2BackingPath(path)
	}
	check := func(count, wantOpens int) []BackingChainIssue {
		t.Helper()
		opens = 0
		got := inspectVMDiskChains(root, read)
		if len(got) != count || opens != wantOpens {
			t.Fatalf("issues %v, opens %d, want %d issues and %d opens", got, opens, count, wantOpens)
		}
		return got
	}
	check(2, 4)[0].Depth = 99
	if got := check(2, 0); got[0].Depth != 2 {
		t.Fatal("caller mutated cache")
	}
	InvalidateVMDiskChains(root)
	check(2, 4)
	writeTestQCOW2(t, parent, "missing.qcow2")
	now := time.Now().Add(time.Hour)
	if err := os.Chtimes(parent, now, now); err != nil {
		t.Fatal(err)
	}
	if got := check(2, 3); !got[0].Broken || !got[1].Broken {
		t.Fatal("external parent change was missed")
	}
	check(2, 0)
	writeTestQCOW2(t, filepath.Join(root, "missing.qcow2"), "")
	if got := check(2, 4); got[0].Broken {
		t.Fatal("repair missed")
	}
	toml := filepath.Join(dir, "vm000", "vm.toml")
	if err := os.WriteFile(toml, []byte("disk = 'alternate.qcow2'"), 0644); err != nil {
		t.Fatal(err)
	}
	check(1, 3)
	writeTestQCOW2(t, filepath.Join(dir, "vm000", "alternate.qcow2"), parent)
	check(2, 4)
	writeTestQCOW2(t, filepath.Join(dir, "vm002", "disk.qcow2"), parent)
	check(3, 5)
}

func TestChainCacheConfigWithPreservedMetadata(t *testing.T) {
	root, dir, _ := chainFixture(t, 1)
	vm := filepath.Join(dir, "vm000")
	writeTestQCOW2(t, filepath.Join(vm, "flat.qcow2"), "")
	config := filepath.Join(vm, "vm.toml")
	stamp := time.Now().Add(-time.Hour).Truncate(time.Second)
	write := func(path, disk string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("disk = '"+disk+".qcow2'"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	write(config, "disk")
	if len(InspectVMDiskChains(root)) != 1 {
		t.Fatal("expected the initial deep chain")
	}
	version, _ := chainFileVersion(config)
	write(config, "flat")
	if got, ok := chainFileVersion(config); !ok || got != version || len(InspectVMDiskChains(root)) != 0 {
		t.Fatal("same-metadata in-place config rewrite was missed")
	}
	write(config+".new", "disk")
	if err := os.Rename(config+".new", config); err != nil {
		t.Fatal(err)
	}
	assertReplacedChainFile(t, config, version)
	if len(InspectVMDiskChains(root)) != 1 {
		t.Fatal("same-metadata config replacement was missed")
	}
}

func assertReplacedChainFile(t *testing.T, path string, before chainVersion) {
	t.Helper()
	after, ok := chainFileVersion(path)
	if !ok || after.id == before.id {
		t.Fatalf("file identity unchanged after replacement: %v -> %v", before, after)
	}
	after.id = before.id
	if after != before {
		t.Fatalf("replacement changed other metadata: %v -> %v", before, after)
	}
}

func TestChainCacheImageReplacement(t *testing.T) {
	for _, target := range []string{"disk", "parent"} {
		t.Run(target, func(t *testing.T) {
			root, dir, image := chainFixture(t, 2)
			want := 0
			if target == "disk" {
				image = filepath.Join(dir, "vm000", "disk.qcow2")
				want = 1 // The second VM still uses the original shared parent.
			}
			before, ok := chainFileVersion(image)
			if !ok || len(InspectVMDiskChains(root)) != 2 {
				t.Fatal("expected two cached deep chains")
			}
			replacement := image + ".new"
			writeTestQCOW2(t, replacement, "")
			if err := os.Chtimes(replacement, before.modified, before.modified); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(replacement, image); err != nil {
				t.Fatal(err)
			}
			assertReplacedChainFile(t, image, before)
			if got := InspectVMDiskChains(root); len(got) != want || (want == 1 && got[0].VMName != "vm001") {
				t.Fatalf("stale report after replacing %s: %v", target, got)
			}
		})
	}
}

func TestChainCacheRecheckDeadline(t *testing.T) {
	root, _, parent := chainFixture(t, 1)
	stamp := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(parent, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	if len(InspectVMDiskChains(root)) != 1 {
		t.Fatal("expected the initial deep chain")
	}
	cache := chainsForRoot(root)
	if cache.recheckAt.Before(before.Add(time.Minute)) || cache.recheckAt.After(time.Now().Add(time.Minute)) {
		t.Fatalf("unexpected deadline %v", cache.recheckAt)
	}
	writeTestQCOW2(t, parent, "")
	if err := os.Chtimes(parent, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if len(InspectVMDiskChains(root)) != 1 {
		t.Fatal("expected a hit before the deadline")
	}
	cache.recheckAt = time.Now()
	if len(InspectVMDiskChains(root)) != 0 || !cache.recheckAt.After(time.Now()) {
		t.Fatal("deadline did not refresh unchanged metadata and renew cache")
	}
}

func TestChainScanWalkLimits(t *testing.T) {
	root, dir, parent := chainFixture(t, 2)
	writeTestQCOW2(t, parent, filepath.Join(dir, "vm000", "disk.qcow2"))
	got := InspectVMDiskChains(root)
	if len(got) != 2 || !got[0].Broken || got[0].Depth != 2 || !got[1].Broken || got[1].Depth != 3 {
		t.Fatalf("cycle depths %v", got)
	}
	for i := range 34 {
		writeTestQCOW2(t, parent, fmt.Sprintf("%d.qcow2", i))
		parent = filepath.Join(root, fmt.Sprintf("%d.qcow2", i))
	}
	InvalidateVMDiskChains(root)
	if got = InspectVMDiskChains(root); len(got) != 2 || !got[0].Broken || got[0].Depth != 32 {
		t.Fatalf("limit %v", got)
	}
}

func BenchmarkVMDiskChains100(b *testing.B) {
	root, _, _ := chainFixture(b, 100)
	benchmarkChainCache(b, root)
}

func BenchmarkVMDiskChains100WithConfig(b *testing.B) {
	root, dir, _ := chainFixture(b, 100)
	for i := range 100 {
		path := filepath.Join(dir, fmt.Sprintf("vm%03d", i), "vm.toml")
		if err := os.WriteFile(path, []byte("disk = 'disk.qcow2'"), 0644); err != nil {
			b.Fatal(err)
		}
	}
	benchmarkChainCache(b, root)
}

func benchmarkChainCache(b *testing.B, root string) {
	for _, invalidate := range []bool{false, true} {
		name := "Hit"
		if invalidate {
			name = "Invalidate"
		}
		b.Run(name, func(b *testing.B) {
			InspectVMDiskChains(root)
			opens := 0
			read := func(path string) (string, bool, error) {
				opens++
				return ReadQCOW2BackingPath(path)
			}
			b.ReportAllocs()
			for b.Loop() {
				if invalidate {
					InvalidateVMDiskChains(root)
				}
				if got := inspectVMDiskChains(root, read); len(got) != 100 {
					b.Fatal(len(got))
				}
			}
			b.ReportMetric(float64(opens)/float64(b.N), "opens/op")
		})
	}
}
