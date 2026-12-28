package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
)

func TestSaveImageFileHardLinkAndOverwrite(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "ubuntu.iso")
	content := strings.Repeat("iso-bytes-", 4096)
	if err := os.WriteFile(src, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	// Same filesystem, destination absent: hard link is used (no extra copy).
	dest := filepath.Join(dir, "saved.iso")
	if err := saveImageFile(src, dest); err != nil {
		t.Fatal(err)
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		t.Fatal(err)
	}
	dstInfo, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(srcInfo, dstInfo) {
		t.Fatal("expected a hard link for a same-filesystem save")
	}

	// Destination already exists with different content: staged copy replaces it.
	older := filepath.Join(dir, "older.iso")
	if err := os.WriteFile(older, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := saveImageFile(src, older); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(older)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != content {
		t.Fatalf("overwritten destination has wrong content: got %d bytes, want %d", len(got), len(content))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".reims-save-") {
			t.Fatalf("staging file was not cleaned up: %s", e.Name())
		}
	}

	// Saving onto the source itself is a no-op and preserves the file.
	if err := saveImageFile(src, src); err != nil {
		t.Fatal(err)
	}
	got, err = os.ReadFile(src)
	if err != nil || string(got) != content {
		t.Fatal("saving onto the source damaged it")
	}
}

func TestSaveImageFileRejectsBadTargets(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source.img")
	if err := os.WriteFile(src, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	targetDir := filepath.Join(dir, "target-dir")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := saveImageFile(src, targetDir); err == nil {
		t.Fatal("expected error when saving onto a directory")
	}
	if err := saveImageFile(filepath.Join(dir, "missing.img"), filepath.Join(dir, "out.img")); err == nil {
		t.Fatal("expected error when source is missing")
	}
	if _, err := os.Stat(filepath.Join(dir, "out.img")); !os.IsNotExist(err) {
		t.Fatal("destination should not be created when source is missing")
	}
}

func TestSaveLinuxVMImageAs(t *testing.T) {
	dir := t.TempDir()
	image, ok := linuxImageByID("debian-13.8.0-netinst-amd64")
	if !ok {
		t.Fatal("built-in image missing from catalog")
	}
	dest := filepath.Join(dir, "custom", image.Filename)
	cfg := config.Config{DataRoot: dir}
	a := &App{cfg: &cfg}
	if _, err := a.SaveLinuxVMImageAs(image.ID, dest); err == nil {
		t.Fatal("expected error when image is not cached")
	}
	src := linuxISOPath(cfg, image)
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("cached-iso"), 0o644); err != nil {
		t.Fatal(err)
	}
	saved, err := a.SaveLinuxVMImageAs(image.ID, dest)
	if err != nil {
		t.Fatal(err)
	}
	if saved != dest {
		t.Fatalf("saved path = %q, want %q", saved, dest)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != "cached-iso" {
		t.Fatalf("saved content mismatch: %q, %v", got, err)
	}
	// Empty destination simulates a cancelled save dialog.
	if out, err := a.SaveLinuxVMImageAs(image.ID, ""); err != nil || out != "" {
		t.Fatalf("cancelled save should be a no-op: %q, %v", out, err)
	}
}

func TestSaveImageFileWithProgress(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src.img")
	content := strings.Repeat("img", 20000)
	if err := os.WriteFile(src, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	// An existing destination forces the streaming copy path.
	dest := filepath.Join(dir, "dest.img")
	if err := os.WriteFile(dest, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	var reports [][2]int64
	if err := saveImageFileWithProgress(src, dest, func(done, total int64) {
		reports = append(reports, [2]int64{done, total})
	}); err != nil {
		t.Fatal(err)
	}
	if len(reports) == 0 {
		t.Fatal("expected progress reports during copy")
	}
	want := int64(len(content))
	for _, r := range reports {
		if r[1] != want || r[0] < 0 || r[0] > want {
			t.Fatalf("bad progress report: done=%d total=%d, want total=%d", r[0], r[1], want)
		}
	}
	if last := reports[len(reports)-1]; last[0] != want {
		t.Fatalf("final progress = %d/%d, want 100%%", last[0], want)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != content {
		t.Fatalf("copied content mismatch: %v", err)
	}

	// Hard-link path also reports completion so the UI reaches 100%.
	link := filepath.Join(dir, "link.img")
	var linkReports [][2]int64
	if err := saveImageFileWithProgress(src, link, func(done, total int64) {
		linkReports = append(linkReports, [2]int64{done, total})
	}); err != nil {
		t.Fatal(err)
	}
	if len(linkReports) == 0 || linkReports[len(linkReports)-1] != [2]int64{want, want} {
		t.Fatalf("hard-link progress = %v, want %d/%d", linkReports, want, want)
	}
}

func TestSaveLinuxVMImageAsEmitsProgressTask(t *testing.T) {
	dir := t.TempDir()
	image, ok := linuxImageByID("debian-13.8.0-netinst-amd64")
	if !ok {
		t.Fatal("built-in image missing from catalog")
	}
	cfg := config.Config{DataRoot: dir}
	a := &App{cfg: &cfg}
	var updates []Task
	a.tasks.mgr.emit = func(task Task) { updates = append(updates, task) }
	src := linuxISOPath(cfg, image)
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte(strings.Repeat("iso", 4096)), 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "copy", image.Filename)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := a.SaveLinuxVMImageAs(image.ID, dest); err != nil {
		t.Fatal(err)
	}
	if len(updates) == 0 {
		t.Fatal("expected task progress events")
	}
	var sawRunningPercent, sawDone bool
	for _, task := range updates {
		if task.Kind != "image-save" {
			t.Fatalf("unexpected task kind %q", task.Kind)
		}
		if task.Status == TaskRunning && task.Percent >= 0 && task.Percent <= 100 {
			sawRunningPercent = true
		}
		if task.Status == TaskDone && task.Percent == 100 && task.Result == dest {
			sawDone = true
		}
	}
	if !sawRunningPercent || !sawDone {
		t.Fatalf("missing running percent or 100%% done task: %+v", updates)
	}
}
