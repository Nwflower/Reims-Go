package reims

import (
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveCompactQCOW2Options(t *testing.T) {
	src := QCOW2CreateOptions{Compat: "0.10", ClusterSize: 131072, ExtendedL2: boolPtr(false)}
	if got := ResolveCompactQCOW2Options(src, CompactDiskOptions{}); got.OptionString() != src.OptionString() {
		t.Fatalf("compact changed source options: %s", got.OptionString())
	}
	optimize := CompactDiskOptions{EnableExtendedL2: true}
	got := ResolveCompactQCOW2Options(src, optimize)
	if got.Compat != "1.1" || got.ClusterSize != src.ClusterSize || got.ExtendedL2 == nil || !*got.ExtendedL2 || *src.ExtendedL2 {
		t.Fatalf("unexpected optimized options: %s", got.OptionString())
	}
	got = ResolveCompactQCOW2Options(QCOW2CreateOptions{}, optimize)
	if got.Compat != "1.1" || got.ClusterSize != 65536 || got.ExtendedL2 == nil || !*got.ExtendedL2 {
		t.Fatalf("unexpected optimized defaults: %s", got.OptionString())
	}
	rich := QCOW2CreateOptions{
		Compat:          "1.1",
		ClusterSize:     131072,
		LazyRefcounts:   boolPtr(true),
		ExtendedL2:      boolPtr(true),
		RefcountBits:    16,
		CompressionType: "zstd",
	}
	got = ResolveCompactQCOW2Options(rich, optimize)
	if got.OptionString() != rich.OptionString() {
		t.Fatalf("optimize altered existing v3 options: got %s, want %s", got.OptionString(), rich.OptionString())
	}
}

func TestDiskRewriteRefusesSnapshotsAndBackingFiles(t *testing.T) {
	dir := t.TempDir()
	disk := filepath.Join(dir, "disk.qcow2")
	missingQemuImg := filepath.Join(dir, "missing-qemu-img")
	hdr := make([]byte, 104)
	copy(hdr, "QFI\xfb")
	binary.BigEndian.PutUint32(hdr[4:8], 3)
	binary.BigEndian.PutUint32(hdr[60:64], 2)
	for _, want := range []string{"2 restore point(s); delete internal snapshots first", "CoW overlay"} {
		if want == "CoW overlay" {
			binary.BigEndian.PutUint32(hdr[60:64], 0)
			binary.BigEndian.PutUint64(hdr[8:16], 104)
			hdr = append(hdr, "base.qcow2"...)
			binary.BigEndian.PutUint32(hdr[16:20], uint32(len(hdr)-104))
		}
		if err := os.WriteFile(disk, hdr, 0o644); err != nil {
			t.Fatal(err)
		}
		_, compactErr := CompactDisk(context.Background(), missingQemuImg, nil, disk, nil, nil)
		_, optimizeErr := CompactDiskWithOptions(context.Background(), missingQemuImg, nil, disk, CompactDiskOptions{EnableExtendedL2: true}, nil, nil)
		for _, err := range []error{compactErr, optimizeErr} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("rewrite error = %v, want %q", err, want)
			}
		}
	}
}

func TestParseResizeTarget(t *testing.T) {
	const gib = uint64(1) << 30
	cur := 128 * gib

	got, arg, err := ParseResizeTarget(cur, "256G")
	if err != nil || got != 256*gib || arg != "256G" {
		t.Fatalf("ParseResizeTarget(256G) = (%d, %q, %v)", got, arg, err)
	}
	got, arg, err = ParseResizeTarget(cur, "+64g")
	if err != nil || got != 192*gib || arg != "+64G" {
		t.Fatalf("ParseResizeTarget(+64g) = (%d, %q, %v)", got, arg, err)
	}
	for _, bad := range []string{"128G", "64G", "-32G", "0G", "+0G", "abc", "99999G"} {
		if _, _, err := ParseResizeTarget(cur, bad); err == nil {
			t.Fatalf("ParseResizeTarget(%q) expected error", bad)
		}
	}
}

func TestHasQCOW2BackingFile(t *testing.T) {
	dir := t.TempDir()
	standalone := filepath.Join(dir, "standalone.qcow2")
	overlay := filepath.Join(dir, "overlay.qcow2")

	var h [16]byte
	copy(h[:4], "QFI\xfb")
	binary.BigEndian.PutUint32(h[4:8], 3)
	if err := os.WriteFile(standalone, h[:], 0o644); err != nil {
		t.Fatal(err)
	}
	if has, err := HasQCOW2BackingFile(standalone); err != nil || has {
		t.Fatalf("standalone HasQCOW2BackingFile = (%v, %v), want (false, nil)", has, err)
	}

	binary.BigEndian.PutUint64(h[8:16], 104)
	if err := os.WriteFile(overlay, h[:], 0o644); err != nil {
		t.Fatal(err)
	}
	if has, err := HasQCOW2BackingFile(overlay); err != nil || !has {
		t.Fatalf("overlay HasQCOW2BackingFile = (%v, %v), want (true, nil)", has, err)
	}
}

func TestParseShowAudioBackend(t *testing.T) {
	cases := []struct {
		line        string
		wantAudio   bool
		wantBackend string
	}{
		{"  audio           on", true, "auto"},
		{"  audio           off", false, "auto"},
		{"  audio           dsound", true, "dsound"},
		{"  audio           none", true, "none"},
		{"  audio           wav", true, "wav"},
	}
	for _, tc := range cases {
		d := ParseShow("vm", "vm\n"+tc.line+"\n")
		if d.Audio != tc.wantAudio || d.AudioBackend != tc.wantBackend {
			t.Fatalf("ParseShow(%q) = (Audio=%v, Backend=%q), want (%v, %q)",
				tc.line, d.Audio, d.AudioBackend, tc.wantAudio, tc.wantBackend)
		}
	}
}

func TestResizeAndCompactRealQemuImg(t *testing.T) {
	qemuImg := os.Getenv("REIMS_GO_TEST_QEMU_IMG")
	if qemuImg == "" {
		t.Skip("set REIMS_GO_TEST_QEMU_IMG to test ResizeDisk and CompactDisk with real qemu-img")
	}
	dir := t.TempDir()
	disk := filepath.Join(dir, "test.qcow2")
	if out, err := exec.Command(qemuImg, "create", "-f", "qcow2", disk, "64M").CombinedOutput(); err != nil {
		t.Fatalf("create qcow2: %v (%s)", err, string(out))
	}
	res, err := ResizeDisk(context.Background(), qemuImg, nil, disk, "+64M", nil, nil)
	if err != nil {
		t.Fatalf("ResizeDisk(+64M): %v", err)
	}
	if res.NewVirtualBytes != 128<<20 {
		t.Fatalf("NewVirtualBytes = %d, want %d", res.NewVirtualBytes, 128<<20)
	}
	cmp, err := CompactDisk(context.Background(), qemuImg, nil, disk, nil, nil)
	if err != nil {
		t.Fatalf("CompactDisk: %v", err)
	}
	if cmp.AfterBytes == 0 {
		t.Fatalf("CompactDisk AfterBytes = 0")
	}

	// Verify non-default qcow2 options (cluster_size, lazy_refcounts, extended_l2)
	// are preserved across both CompactDisk and CreateCoWOverlay.
	customDisk := filepath.Join(dir, "custom.qcow2")
	if out, err := exec.Command(qemuImg, "create", "-f", "qcow2",
		"-o", "compat=1.1,cluster_size=131072,lazy_refcounts=on,extended_l2=on,refcount_bits=16",
		customDisk, "64M").CombinedOutput(); err != nil {
		t.Fatalf("create custom qcow2: %v (%s)", err, string(out))
	}
	beforeOpts, err := InspectQCOW2CreateOptions(context.Background(), qemuImg, nil, customDisk)
	if err != nil {
		t.Fatalf("InspectQCOW2CreateOptions(before): %v", err)
	}
	if beforeOpts.ClusterSize != 131072 || beforeOpts.LazyRefcounts == nil || !*beforeOpts.LazyRefcounts || beforeOpts.ExtendedL2 == nil || !*beforeOpts.ExtendedL2 {
		t.Fatalf("unexpected beforeOpts: %+v", beforeOpts)
	}

	if _, err := CompactDisk(context.Background(), qemuImg, nil, customDisk, nil, nil); err != nil {
		t.Fatalf("CompactDisk(custom): %v", err)
	}
	afterCompactOpts, err := InspectQCOW2CreateOptions(context.Background(), qemuImg, nil, customDisk)
	if err != nil {
		t.Fatalf("InspectQCOW2CreateOptions(after compact): %v", err)
	}
	if afterCompactOpts.OptionString() != beforeOpts.OptionString() {
		t.Fatalf("CompactDisk lost qcow2 options:\n got  %s\n want %s", afterCompactOpts.OptionString(), beforeOpts.OptionString())
	}

	overlay := filepath.Join(dir, "custom-overlay.qcow2")
	if err := CreateCoWOverlay(context.Background(), qemuImg, nil, customDisk, overlay, nil, nil); err != nil {
		t.Fatalf("CreateCoWOverlay(custom): %v", err)
	}
	overlayOpts, err := InspectQCOW2CreateOptions(context.Background(), qemuImg, nil, overlay)
	if err != nil {
		t.Fatalf("InspectQCOW2CreateOptions(overlay): %v", err)
	}
	if overlayOpts.OptionString() != beforeOpts.OptionString() {
		t.Fatalf("CreateCoWOverlay lost qcow2 options:\n got  %s\n want %s", overlayOpts.OptionString(), beforeOpts.OptionString())
	}
}

func TestParseQCOW2CreateOptionsFromInfoJSON(t *testing.T) {
	raw := []byte(`{
		"format": "qcow2",
		"cluster-size": 131072,
		"format-specific": {
			"type": "qcow2",
			"data": {
				"compat": "1.1",
				"compression-type": "zstd",
				"lazy-refcounts": true,
				"refcount-bits": 16,
				"extended-l2": true
			}
		}
	}`)
	opts, err := ParseQCOW2CreateOptionsFromInfoJSON(raw)
	if err != nil {
		t.Fatalf("ParseQCOW2CreateOptionsFromInfoJSON: %v", err)
	}
	want := "compat=1.1,cluster_size=131072,lazy_refcounts=on,extended_l2=on,refcount_bits=16,compression_type=zstd"
	if got := opts.OptionString(); got != want {
		t.Fatalf("OptionString() = %q, want %q", got, want)
	}

	// compat=0.10 must omit v3-only options.
	v2 := QCOW2CreateOptions{
		Compat:        "0.10",
		ClusterSize:   65536,
		LazyRefcounts: boolPtr(true),
		ExtendedL2:    boolPtr(true),
		RefcountBits:  16,
	}
	if got := v2.OptionString(); got != "compat=0.10,cluster_size=65536" {
		t.Fatalf("compat=0.10 OptionString() = %q", got)
	}

	// Non-qcow2 format rejected.
	if _, err := ParseQCOW2CreateOptionsFromInfoJSON([]byte(`{"format":"raw"}`)); err == nil {
		t.Fatal("expected error for raw format")
	}
}
