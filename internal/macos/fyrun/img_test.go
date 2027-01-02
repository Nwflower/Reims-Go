package fyrun

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func withMockImgExec(t *testing.T, fn func(ctx context.Context, env []string, name string, args ...string) ([]byte, error)) {
	t.Helper()
	prev := runImgHidden
	runImgHidden = fn
	t.Cleanup(func() { runImgHidden = prev })
}

func TestImgCommandsAndJSONParsing(t *testing.T) {
	img := ImgClient{Exe: "fyrun.exe"}

	t.Run("info", func(t *testing.T) {
		var gotArgs []string
		withMockImgExec(t, func(_ context.Context, _ []string, _ string, args ...string) ([]byte, error) {
			gotArgs = append([]string(nil), args...)
			return []byte(`{"format":"qcow2","virtual_size":137438953472,"file_size":196608,"cluster_size":65536,"version":3,"backing_file":null,"allocated_clusters":2}`), nil
		})
		info, err := img.Info(context.Background(), "disk.qcow2")
		if err != nil {
			t.Fatalf("Info: %v", err)
		}
		if !slices.Equal(gotArgs, []string{"img", "info", "--json", "disk.qcow2"}) {
			t.Fatalf("args = %q", gotArgs)
		}
		if info.Format != "qcow2" || info.VirtualSize != 137438953472 || info.AllocatedClusters != 2 || info.ClusterSize == nil || *info.ClusterSize != 65536 || info.Version == nil || *info.Version != 3 || info.BackingFile != nil {
			t.Fatalf("unexpected info: %+v", info)
		}
	})

	t.Run("create_convert_resize_rebase_compact", func(t *testing.T) {
		var recorded [][]string
		withMockImgExec(t, func(_ context.Context, _ []string, _ string, args ...string) ([]byte, error) {
			recorded = append(recorded, append([]string(nil), args...))
			return nil, nil
		})
		ctx := context.Background()
		if err := img.Create(ctx, ImgCreateOptions{
			Path: "ov.qcow2", Size: "128G", Format: "qcow2", ClusterBits: 16,
			Backing: "base.qcow2", BackingRoot: "/root", Overwrite: true,
		}); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := img.Convert(ctx, ImgConvertOptions{
			Src: "in.raw", Dst: "out.qcow2", SrcFormat: "raw", DstFormat: "qcow2",
			ClusterBits: 16, Overwrite: true, Compact: true,
		}); err != nil {
			t.Fatalf("Convert: %v", err)
		}
		if err := img.Resize(ctx, "disk.qcow2", "+64G"); err != nil {
			t.Fatalf("Resize: %v", err)
		}
		if err := img.Rebase(ctx, ImgRebaseOptions{Path: "ov.qcow2", Backing: "base.qcow2", BackingFormat: "qcow2"}); err != nil {
			t.Fatalf("Rebase: %v", err)
		}
		if err := img.Rebase(ctx, ImgRebaseOptions{Path: "ov.qcow2", Backing: ""}); err != nil {
			t.Fatalf("Rebase(clear): %v", err)
		}
		if err := img.Compact(ctx, "disk.qcow2"); err != nil {
			t.Fatalf("Compact: %v", err)
		}

		want := [][]string{
			{"img", "create", "-f", "qcow2", "--cluster-bits", "16", "--backing", "base.qcow2", "--backing-root", "/root", "--overwrite", "ov.qcow2", "128G"},
			{"img", "convert", "-f", "raw", "-O", "qcow2", "--cluster-bits", "16", "--overwrite", "--compact", "in.raw", "out.qcow2"},
			{"img", "resize", "disk.qcow2", "+64G"},
			{"img", "rebase", "-u", "-b", "base.qcow2", "-F", "qcow2", "ov.qcow2"},
			{"img", "rebase", "-u", "-b", "", "ov.qcow2"},
			{"img", "compact", "disk.qcow2"},
		}
		if len(recorded) != len(want) {
			t.Fatalf("recorded %d calls, want %d", len(recorded), len(want))
		}
		for i := range want {
			if !slices.Equal(recorded[i], want[i]) {
				t.Fatalf("call %d = %q, want %q", i, recorded[i], want[i])
			}
		}
	})

	t.Run("check_valid_and_corrupt", func(t *testing.T) {
		withMockImgExec(t, func(_ context.Context, _ []string, _ string, _ ...string) ([]byte, error) {
			return []byte(`{"format":"qcow2","valid":true,"errors":[],"allocated_clusters":10,"snapshot_count":2}`), nil
		})
		res, err := img.Check(context.Background(), "good.qcow2")
		if err != nil || !res.Valid || res.AllocatedClusters != 10 || res.SnapshotCount != 2 {
			t.Fatalf("Check(good) = (%+v, %v)", res, err)
		}

		// When fyrun img check finds corruption, it writes JSON + stderr error and exits 1.
		withMockImgExec(t, func(_ context.Context, _ []string, _ string, _ ...string) ([]byte, error) {
			return []byte("{\"format\":\"qcow2\",\"valid\":false,\"errors\":[\"refcount mismatch\"],\"allocated_clusters\":3,\"snapshot_count\":0}\nerror: check bad.qcow2: refcount mismatch\n"), errors.New("exit status 1")
		})
		res, err = img.Check(context.Background(), "bad.qcow2")
		if err != nil || res.Valid || len(res.Errors) != 1 || res.Errors[0] != "refcount mismatch" {
			t.Fatalf("Check(corrupt) = (%+v, %v)", res, err)
		}
	})

	t.Run("validation_rejects_bad_inputs", func(t *testing.T) {
		ctx := context.Background()
		if err := img.Create(ctx, ImgCreateOptions{Path: "a.qcow2", Size: "1G", BackingRoot: "/root"}); err == nil {
			t.Fatal("expected error for --backing-root without --backing")
		}
		if err := img.Create(ctx, ImgCreateOptions{Path: "a.qcow2", Size: "1G", ClusterBits: 8}); err == nil {
			t.Fatal("expected error for cluster bits out of range")
		}
		if err := img.Convert(ctx, ImgConvertOptions{Src: "a", Dst: "b", DstFormat: "vmdk"}); err == nil {
			t.Fatal("expected error for unsupported convert format")
		}
		if err := img.Rebase(ctx, ImgRebaseOptions{Path: "a.qcow2", Backing: "", BackingFormat: "qcow2"}); err == nil {
			t.Fatal("expected error for backing format when clearing backing")
		}
	})
}

func writeStandaloneQCOW2Header(t *testing.T, path string, backing string) {
	t.Helper()
	buf := make([]byte, 128)
	copy(buf[0:4], []byte{'Q', 'F', 'I', 0xfb})
	binary.BigEndian.PutUint32(buf[4:8], 3)
	if backing != "" {
		binary.BigEndian.PutUint64(buf[8:16], 64)
		binary.BigEndian.PutUint32(buf[16:20], uint32(len(backing)))
		copy(buf[64:], []byte(backing))
	}
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestImgMapAndIsBlankDiskFailClosed(t *testing.T) {
	img := ImgClient{Exe: "fyrun.exe"}
	dir := t.TempDir()
	standalone := filepath.Join(dir, "blank.qcow2")
	writeStandaloneQCOW2Header(t, standalone, "")
	linked := filepath.Join(dir, "linked.qcow2")
	writeStandaloneQCOW2Header(t, linked, "base.qcow2")

	// Standalone disk with single zero/unallocated extent -> blank.
	withMockImgExec(t, func(_ context.Context, _ []string, _ string, args ...string) ([]byte, error) {
		if !slices.Equal(args, []string{"img", "map", "--json", standalone}) {
			t.Fatalf("unexpected args: %q", args)
		}
		return []byte(`[{"start":0,"length":137438953472,"depth":0,"present":false,"zero":true,"data":false}]`), nil
	})
	blank, err := img.IsBlankDisk(context.Background(), standalone)
	if err != nil || !blank {
		t.Fatalf("IsBlankDisk(blank) = (%v, %v), want (true, nil)", blank, err)
	}

	// Allocated data extent -> NOT blank.
	withMockImgExec(t, func(_ context.Context, _ []string, _ string, _ ...string) ([]byte, error) {
		return []byte(`[{"start":0,"length":65536,"depth":0,"present":true,"zero":false,"data":true,"offset":327680}]`), nil
	})
	blank, err = img.IsBlankDisk(context.Background(), standalone)
	if err != nil || blank {
		t.Fatalf("IsBlankDisk(allocated) = (%v, %v), want (false, nil)", blank, err)
	}

	// Missing required fields in map JSON -> fails closed (false).
	withMockImgExec(t, func(_ context.Context, _ []string, _ string, _ ...string) ([]byte, error) {
		return []byte(`[{"start":0,"length":65536,"zero":true}]`), nil
	})
	blank, err = img.IsBlankDisk(context.Background(), standalone)
	if err != nil || blank {
		t.Fatalf("IsBlankDisk(missing fields) = (%v, %v), want (false, nil)", blank, err)
	}

	// Unsupported `img map` subcommand -> fails closed (false, err).
	withMockImgExec(t, func(_ context.Context, _ []string, _ string, _ ...string) ([]byte, error) {
		return []byte("unknown img subcommand: map"), errors.New("exit status 2")
	})
	blank, err = img.IsBlankDisk(context.Background(), standalone)
	if err == nil || blank {
		t.Fatalf("IsBlankDisk(unsupported map) = (%v, %v), want (false, err)", blank, err)
	}

	// Backing chain -> NOT blank (fails closed without even invoking map).
	called := false
	withMockImgExec(t, func(_ context.Context, _ []string, _ string, _ ...string) ([]byte, error) {
		called = true
		return []byte(`[{"start":0,"length":65536,"depth":0,"present":false,"zero":true,"data":false}]`), nil
	})
	blank, err = img.IsBlankDisk(context.Background(), linked)
	if err != nil || blank || called {
		t.Fatalf("IsBlankDisk(linked) = (%v, %v, called=%v), want (false, nil, false)", blank, err, called)
	}

	// Windows raw device path -> NOT blank.
	blank, err = img.IsBlankDisk(context.Background(), `\\.\PhysicalDrive1`)
	if err != nil || blank {
		t.Fatalf("IsBlankDisk(raw device) = (%v, %v), want (false, nil)", blank, err)
	}
}

func TestSnapshotWrappersUseSharedImgRunner(t *testing.T) {
	img := ImgClient{Exe: "fyrun.exe"}
	var calls [][]string
	withMockImgExec(t, func(_ context.Context, _ []string, _ string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string(nil), args...))
		if len(args) >= 3 && args[1] == "snapshot" && args[2] == "list" {
			return []byte(`[{"id":"1","name":"base","vm_state_size":0,"date_sec":1700000000}]`), nil
		}
		return nil, nil
	})
	snaps, err := img.ListSnapshots(context.Background(), "disk.qcow2")
	if err != nil || len(snaps) != 1 || snaps[0].Name != "base" {
		t.Fatalf("ListSnapshots = (%+v, %v)", snaps, err)
	}
	if err := img.RunSnapshot(context.Background(), "restore", "base", "disk.qcow2"); err != nil {
		t.Fatalf("RunSnapshot: %v", err)
	}
	if !slices.Equal(calls[0], []string{"img", "snapshot", "list", "--json", "disk.qcow2"}) {
		t.Fatalf("list args = %q", calls[0])
	}
	if !slices.Equal(calls[1], []string{"img", "snapshot", "apply", "base", "disk.qcow2"}) {
		t.Fatalf("apply args = %q", calls[1])
	}
}
