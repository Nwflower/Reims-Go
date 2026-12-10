package runtime

import (
	"archive/tar"
	"archive/zip"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
)

func TestReplacementRejectsArchiveLinks(t *testing.T) {
	const id = "candidate"
	const executable = "bin/reims-ctl.exe"
	const qemu = "qemu/bin/qemu-system-x86_64.exe"
	const receipt = `{"commit":"candidate"}`
	for _, tc := range []struct {
		name    string
		zipMode os.FileMode
		entries []tarEntry
		badPath string
	}{
		{name: "zip symlink", zipMode: os.ModeSymlink, badPath: executable},
		{name: "zip named pipe", zipMode: os.ModeNamedPipe, badPath: executable},
		{name: "tar executable symlink", badPath: executable, entries: []tarEntry{
			{name: "manifest.json", body: receipt}, {name: "payload.exe", body: "new"},
			{name: executable, typeflag: tar.TypeSymlink, linkname: "../payload.exe"},
		}},
		{name: "tar executable hardlink", badPath: executable, entries: []tarEntry{
			{name: "manifest.json", body: receipt}, {name: "payload.exe", body: "new"},
			{name: executable, typeflag: tar.TypeLink, linkname: "payload.exe"},
		}},
		{name: "wrapped tar manifest symlink", badPath: "manifest.json", entries: []tarEntry{
			{name: "bundle/receipt.json", body: receipt},
			{name: "bundle/manifest.json", typeflag: tar.TypeSymlink, linkname: "receipt.json"},
			{name: "bundle/" + executable, body: "new"}, {name: "bundle/" + qemu, body: "new"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{DataRoot: t.TempDir()}
			path := filepath.Join(t.TempDir(), "candidate.tar.zst")
			old := installSelectedFixture(t, &cfg, path, id)
			if tc.zipMode != 0 {
				path = filepath.Join(filepath.Dir(path), "candidate.zip")
				f, err := os.Create(path)
				if err != nil {
					t.Fatal(err)
				}
				w := zip.NewWriter(f)
				for _, entry := range []struct {
					name, body string
					mode       os.FileMode
				}{{"manifest.json", receipt, 0o644}, {qemu, "new", 0o755}, {executable, "payload.exe", tc.zipMode | 0o755}} {
					header := zip.FileHeader{Name: entry.name, Method: zip.Store}
					header.SetMode(entry.mode)
					writer, err := w.CreateHeader(&header)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := writer.Write([]byte(entry.body)); err != nil {
						t.Fatal(err)
					}
				}
				if err := errors.Join(w.Close(), f.Close()); err != nil {
					t.Fatal(err)
				}
			} else {
				writeTestTarZst(t, path, append(tc.entries, tarEntry{name: qemu, body: "new"}))
			}
			want := "invalid required file " + tc.badPath
			if tc.zipMode != 0 {
				want = "unsupported zip entry type " + tc.zipMode.String() + " for " + tc.badPath
			}
			if got, err := InstallFromArchive(&cfg, path, nil); got != nil || err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("installation with %s = %+v, %v; want %q", tc.badPath, got, err, want)
			}
			assertSelectedFixture(t, &cfg, old)
		})
	}
}

func TestReplacementRejectsArchiveIdentityAliases(t *testing.T) {
	for _, tc := range []struct {
		name, oldKind, oldID, kind, id, want string
	}{
		{"dot kind", DefaultKind, "v1", ".", "v1", "invalid runtime kind"},
		{"dot commit in default layout", DefaultKind, "v1", "", ".", "invalid runtime commit"},
		{"dot commit in nested layout", "plugin-demo", "v1", "plugin-demo", ".", "invalid runtime commit"},
		{"trailing dot kind", "plugin-demo", "v1", "plugin-demo.", "v1", "invalid runtime kind"},
		{"trailing dot commit", DefaultKind, "v1", "", "v1.", "invalid runtime commit"},
		{"default kind case alias", DefaultKind, "v1", "REIMS-vGPU", "v1", "invalid runtime kind"},
		{"Stambha kind case alias", StambhaKind, "v1", "Stambha-Hosted", "v1", "invalid runtime kind"},
		{"registered plugin kind case alias", "plugin-demo", "v1", "Plugin-Demo", "v1", "invalid runtime kind"},
		{"reserved commit", DefaultKind, "v1", "", "v1.REPLACE.TMP", "invalid runtime commit"},
		{"reserved kind", DefaultKind, "v1", "v1.replace.tmp", "v2", "invalid runtime kind"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{DataRoot: t.TempDir(), ActiveRuntime: tc.oldKind + "/" + tc.oldID}
			dir := filepath.Join(cfg.RuntimesDir(), tc.oldKind, tc.oldID)
			if tc.oldKind == DefaultKind {
				dir = filepath.Join(cfg.RuntimesDir(), tc.oldID)
			}
			writeFakeRuntime(t, dir, Manifest{Kind: tc.oldKind, Commit: tc.oldID})
			if err := config.Save("", &cfg); err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(t.TempDir(), "incoming.tar.zst")
			writeReplacementArchive(t, archive, tc.kind, tc.id)
			if _, err := InstallFromArchive(&cfg, archive, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("install = %v, want %s", err, tc.want)
			}
			reopened, err := config.LoadExisting(filepath.Join(cfg.DataRoot, "reims-go.json"))
			if err != nil || reopened.ActiveRuntime != cfg.ActiveRuntime {
				t.Fatalf("saved selection = %+v, %v", reopened, err)
			}
			active, err := ResolveForKind(reopened, tc.oldKind)
			if err != nil || !samePath(active.Dir, dir) || active.Commit != tc.oldID {
				t.Fatalf("selected runtime = %+v, %v", active, err)
			}
			assertRuntimeMarker(t, filepath.Join(dir, "bin", "reims-ctl.exe"), "dummy")
			if _, err := os.Lstat(filepath.Join(cfg.RuntimesDir(), tc.oldID+replaceSuffix)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("reserved backup slot is occupied: %v", err)
			}
		})
	}
}

func TestReplacementRejectsDifferentCaseOfInstalledID(t *testing.T) {
	for _, selectedWire2 := range []bool{false, true} {
		name := "recover with original spelling"
		if selectedWire2 {
			name = "preserve selected Wire 2"
		}
		t.Run(name, func(t *testing.T) {
			const id = "1234abc"
			cfg := config.Config{DataRoot: t.TempDir()}
			archive := filepath.Join(t.TempDir(), "candidate.tar.zst")
			old := installSelectedFixture(t, &cfg, archive, id)
			alias := filepath.Join(cfg.RuntimesDir(), strings.ToUpper(id))
			if _, err := os.Lstat(alias); errors.Is(err, os.ErrNotExist) {
				t.Skip("runtime directory is case-sensitive")
			} else if err != nil {
				t.Fatal(err)
			}
			if selectedWire2 {
				writeFakeRuntime(t, filepath.Join(old.Dir, "compat", "wire2"), Manifest{Commit: wire2Commit[:7]})
				cfg.ActiveRuntime = DefaultKind + "/" + id + wire2Suffix
				if err := config.Save("", &cfg); err != nil {
					t.Fatal(err)
				}
			}
			writeReplacementArchive(t, archive, "", strings.ToUpper(id))
			if _, err := InstallFromArchive(&cfg, archive, nil); err == nil || !strings.Contains(err.Error(), "differs in case") {
				t.Fatalf("case-changing replacement = %v", err)
			}
			if selectedWire2 {
				assertRuntimeMarker(t, filepath.Join(old.Dir, "compat", "wire2", "bin", "reims-ctl.exe"), "dummy")
				if err := os.WriteFile(filepath.Join(old.Dir, "manifest.json"), []byte("{"), 0o644); err != nil {
					t.Fatal(err)
				}
				if _, err := InstallFromArchive(&cfg, archive, nil); err == nil || !strings.Contains(err.Error(), "differs in case") {
					t.Fatalf("case-changing replacement with damaged receipt = %v", err)
				}
				assertRuntimeMarker(t, filepath.Join(old.Dir, "compat", "wire2", "bin", "reims-ctl.exe"), "dummy")
				reopened, err := config.LoadExisting(filepath.Join(cfg.DataRoot, "reims-go.json"))
				if err != nil || reopened.ActiveRuntime != cfg.ActiveRuntime {
					t.Fatalf("saved Wire 2 selection = %+v, %v", reopened, err)
				}
				return
			}
			assertSelectedFixture(t, &cfg, old)
			if err := os.Rename(old.Dir, old.Dir+replaceSuffix); err != nil {
				t.Fatal(err)
			}
			if err := RecoverReplacements(cfg.RuntimesDir()); err != nil {
				t.Fatal(err)
			}
			assertSelectedFixture(t, &cfg, old)
		})
	}
}

func TestReplacementRejectsRedirectedRuntimeParent(t *testing.T) {
	for _, rootRedirect := range []bool{false, true} {
		name := "kind directory"
		if rootRedirect {
			name = "kind directory under redirected root"
		}
		t.Run(name, func(t *testing.T) {
			cfg := config.Config{DataRoot: t.TempDir()}
			const kind, id = "plugin-demo", "v1"
			target := t.TempDir()
			if rootRedirect {
				linkRuntimeDirectory(t, cfg.RuntimesDir(), t.TempDir())
			} else if err := cfg.EnsureDirs(); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(cfg.RuntimesDir(), kind)
			final := filepath.Join(target, id)
			writeFakeRuntime(t, final+replaceSuffix, Manifest{Kind: kind, Commit: id})
			linkRuntimeDirectory(t, link, target)
			archive := filepath.Join(t.TempDir(), "incoming.tar.zst")
			writeReplacementArchive(t, archive, kind, id)
			if _, err := InstallFromArchive(&cfg, archive, nil); err == nil || !strings.Contains(err.Error(), "redirected") {
				t.Fatalf("install through %s = %v", link, err)
			}
			if err := RecoverReplacements(cfg.RuntimesDir()); err == nil || !strings.Contains(err.Error(), "redirected") {
				t.Fatalf("recover through %s = %v", link, err)
			}
			assertRuntimeMarker(t, filepath.Join(final+replaceSuffix, "bin", "reims-ctl.exe"), "dummy")
			if _, err := os.Lstat(final); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("target directory changed: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(target, ".reims-go-runtime.lock")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected runtime lock in redirect target: %v", err)
			}
		})
	}
}

func linkRuntimeDirectory(t *testing.T, link, target string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd.exe", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("create junction: %v (%s)", err, out)
		}
	} else if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestReplacementRecoversDefaultBeforePreparingSameNamedKind(t *testing.T) {
	const kind = "plugin-demo"
	cfg := config.Config{DataRoot: t.TempDir()}
	archive := filepath.Join(t.TempDir(), "candidate.tar.zst")
	old := installSelectedFixture(t, &cfg, archive, kind)
	backup := old.Dir + replaceSuffix
	if err := os.Rename(old.Dir, backup); err != nil {
		t.Fatal(err)
	}
	writeReplacementArchive(t, archive, kind, "v1")
	if _, err := InstallFromArchive(&cfg, archive, nil); err == nil || !strings.Contains(err.Error(), "occupied by an installed runtime") {
		t.Fatalf("install into an interrupted default runtime = %v", err)
	}
	assertSelectedFixture(t, &cfg, old)
	for _, path := range []string{backup, filepath.Join(old.Dir, "v1")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected path %s: %v", path, err)
		}
	}
}

func TestReplacementAllowsAuxiliaryManifests(t *testing.T) {
	for _, damage := range []bool{false, true} {
		name := "verified receipt"
		if damage {
			name = "damaged receipt"
		}
		t.Run(name, func(t *testing.T) {
			const id = "candidate"
			cfg := config.Config{DataRoot: t.TempDir()}
			archive := filepath.Join(t.TempDir(), "candidate.tar.zst")
			for _, marker := range []string{"first", "second"} {
				writeTestTarZst(t, archive, []tarEntry{
					{name: "manifest.json", body: `{"commit":"candidate"}`},
					{name: "docs/manifest.json", body: `{}`},
					{name: "notes/manifest.json", body: `{"kind":"candidate","commit":"different"}`},
					{name: "assets/manifest.json", body: `{"kind":"unrelated","commit":"assets"}`},
					{name: "bin/reims-ctl.exe", body: marker},
					{name: "qemu/bin/qemu-system-x86_64.exe", body: "qemu"},
				})
				installed, err := InstallFromArchive(&cfg, archive, nil)
				if err != nil || installed.Commit != id {
					t.Fatalf("install %s = %+v, %v", marker, installed, err)
				}
				assertRuntimeMarker(t, filepath.Join(installed.Dir, "bin", "reims-ctl.exe"), marker)
				assertRuntimeMarker(t, filepath.Join(installed.Dir, "docs", "manifest.json"), "{}")
				if damage && marker == "first" {
					if err := os.WriteFile(filepath.Join(installed.Dir, "manifest.json"), []byte("{"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

func TestReplacementProtectsLegacyNestedKindContainers(t *testing.T) {
	for _, tc := range []struct {
		name      string
		manifest1 string
		manifest2 string
	}{
		{"omitted kind", `{"commit":"v1"}`, `{"commit":"v2"}`},
		{"omitted commit", `{"kind":"plugin-demo"}`, `{"kind":"plugin-demo"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const container = "plugin-demo"
			cfg := config.Config{DataRoot: t.TempDir()}
			v1Dir := filepath.Join(cfg.RuntimesDir(), container, "v1")
			v2Dir := filepath.Join(cfg.RuntimesDir(), container, "v2")
			for _, item := range []struct {
				dir, manifest, payload string
			}{
				{v1Dir, tc.manifest1, "legacy-v1"},
				{v2Dir, tc.manifest2, "legacy-v2"},
			} {
				if err := os.MkdirAll(filepath.Join(item.dir, "bin"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(item.dir, "manifest.json"), []byte(item.manifest), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(item.dir, "bin", "payload"), []byte(item.payload), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			listed, err := List(&cfg)
			if err != nil {
				t.Fatal(err)
			}
			if len(listed) != 2 {
				t.Fatalf("List returned %d runtimes, want 2", len(listed))
			}

			archive := filepath.Join(t.TempDir(), "default.tar.zst")
			writeReplacementArchive(t, archive, DefaultKind, container)
			if _, err := InstallFromArchive(&cfg, archive, nil); err == nil || !strings.Contains(err.Error(), "nested versions") {
				t.Fatalf("InstallFromArchive into legacy nested container = %v, want nested versions error", err)
			}
			assertRuntimeMarker(t, filepath.Join(v1Dir, "bin", "payload"), "legacy-v1")
			assertRuntimeMarker(t, filepath.Join(v2Dir, "bin", "payload"), "legacy-v2")
		})
	}
}

func TestReplacementRejectsTemporaryNamesBeforePublishing(t *testing.T) {
	for _, tc := range []struct {
		kind, id, final, message string
	}{
		{"preview.tmp", "v1", "preview.tmp", "invalid runtime kind"},
		{DefaultKind, "v1.tmp", "v1.tmp", "invalid runtime commit"},
		{"plugin-demo", "v1.TMP", "plugin-demo", "invalid runtime commit"},
	} {
		t.Run(tc.kind+"/"+tc.id, func(t *testing.T) {
			cfg := config.Config{DataRoot: t.TempDir()}
			archive := filepath.Join(t.TempDir(), "incoming.tar.zst")
			writeReplacementArchive(t, archive, tc.kind, tc.id)
			if _, err := InstallFromArchive(&cfg, archive, nil); err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("install = %v, want %s", err, tc.message)
			}
			if _, err := os.Lstat(filepath.Join(cfg.RuntimesDir(), tc.final)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("reserved name was published: %v", err)
			}
		})
	}
}

func TestRecoveryRescansWhenDirectoryDisappears(t *testing.T) {
	for _, disappearBefore := range []string{"Lstat", "ReadDir"} {
		t.Run(disappearBefore, func(t *testing.T) {
			cfg := config.Config{DataRoot: t.TempDir()}
			root := cfg.RuntimesDir()
			dir := filepath.Join(root, "candidate")
			backup := dir + replaceSuffix
			if disappearBefore == "Lstat" {
				writeFakeRuntime(t, dir, Manifest{Commit: "candidate"})
			} else {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				writeFakeRuntime(t, filepath.Join(root, "staged.tmp"), Manifest{Commit: "candidate"})
			}
			readDir := func(path string) ([]os.DirEntry, error) {
				if disappearBefore == "ReadDir" && samePath(path, dir) {
					if err := os.Remove(dir); err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(filepath.Join(root, "staged.tmp"), backup); err != nil {
						t.Fatal(err)
					}
				}
				entries, err := os.ReadDir(path)
				if disappearBefore == "Lstat" && samePath(path, root) {
					if err := os.Rename(dir, backup); err != nil {
						t.Fatal(err)
					}
				}
				return entries, err
			}
			if err := recoverReplacements(root, readDir); err != nil {
				t.Fatal(err)
			}
			assertRuntimeMarker(t, filepath.Join(dir, "bin", "reims-ctl.exe"), "dummy")
			if _, err := os.Lstat(backup); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("backup was not recovered: %v", err)
			}
		})
	}
}

func TestListAndRecoveryIgnoreTemporaryNamesRegardlessOfCase(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	root := cfg.RuntimesDir()
	writeFakeRuntime(t, filepath.Join(root, "legacy.TMP"), Manifest{Commit: "legacy.TMP"})
	writeFakeRuntime(t, filepath.Join(root, "external", "preview.Tmp"), Manifest{Kind: "external", Commit: "preview.Tmp"})
	writeFakeRuntime(t, filepath.Join(root, "external.TMP", "v1"), Manifest{Kind: "external.TMP", Commit: "v1"})
	writeFakeRuntime(t, filepath.Join(root, "external", "v1"), Manifest{Kind: "external", Commit: "v1"})
	backup := filepath.Join(root, "external", "staged.TMP"+replaceSuffix)
	writeFakeRuntime(t, backup, Manifest{Kind: "external", Commit: "staged.TMP"})
	if err := RecoverReplacements(root); err != nil {
		t.Fatal(err)
	}
	assertRuntimeMarker(t, filepath.Join(backup, "bin", "reims-ctl.exe"), "dummy")
	if installed, err := List(&cfg); err != nil || len(installed) != 1 || installed[0].Kind != "external" || installed[0].Commit != "v1" {
		t.Fatalf("installed runtimes = %+v, %v", installed, err)
	}
}

func TestReplacementProtectsKindContainerAndOccupiedBackup(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	const kind = "external-kind"
	archive := filepath.Join(t.TempDir(), "candidate.tar.zst")
	for _, id := range []string{"v1", "v2"} {
		writeReplacementArchive(t, archive, kind, id)
		if _, err := InstallFromArchive(&cfg, archive, nil); err != nil {
			t.Fatalf("install unregistered kind %s/%s: %v", kind, id, err)
		}
	}
	writeReplacementArchive(t, archive, "", kind)
	if _, err := InstallFromArchive(&cfg, archive, nil); err == nil || !strings.Contains(err.Error(), "nested versions") {
		t.Fatalf("default install over kind container = %v", err)
	}
	for _, id := range []string{"v1", "v2"} {
		assertRuntimeMarker(t, filepath.Join(cfg.RuntimesDir(), kind, id, "bin", "reims-ctl.exe"), "new control")
	}

	old := installSelectedFixture(t, &cfg, archive, "existing")
	backup := old.Dir + replaceSuffix
	writeFakeRuntime(t, backup, Manifest{Commit: "existing" + replaceSuffix})
	writeReplacementArchive(t, archive, "", old.Commit)
	if _, err := InstallFromArchive(&cfg, archive, nil); !errors.Is(err, errUnknownBackup) {
		t.Fatalf("overwriting an occupied backup slot = %v", err)
	}
	assertRuntimeMarker(t, filepath.Join(backup, "bin", "reims-ctl.exe"), "dummy")
	assertSelectedFixture(t, &cfg, old)
}

func installSelectedFixture(t *testing.T, cfg *config.Config, path, id string) *Installed {
	t.Helper()
	writeCandidateArchive(t, path, id, "old", "")
	old, err := InstallFromArchive(cfg, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := Activate(t.Context(), cfg, id, nil); err != nil {
		t.Fatal(err)
	}
	return old
}

func assertSelectedFixture(t *testing.T, cfg *config.Config, old *Installed) {
	t.Helper()
	for rel, expected := range old.Manifest.SHA256 {
		hash, err := fileSHA256(filepath.Join(old.Dir, filepath.FromSlash(rel)))
		if err != nil || hash != expected {
			t.Fatalf("%s = %s, %v; want %s", rel, hash, err, expected)
		}
	}
	reopened, err := config.LoadExisting(filepath.Join(cfg.DataRoot, "reims-go.json"))
	if err != nil || reopened.ActiveRuntime != old.Commit {
		t.Fatalf("saved selection = %+v, %v", reopened, err)
	}
	active, err := ResolveActive(reopened)
	if err != nil || active.Dir != old.Dir || !active.Active {
		t.Fatalf("active = %+v, %v", active, err)
	}
}

func assertRuntimeMarker(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("file %s = %q, %v; want %q", path, got, err, want)
	}
}

func writeReplacementArchive(t *testing.T, path, kind, id string) {
	t.Helper()
	manifest, err := json.Marshal(Manifest{Kind: kind, Commit: id, License: "GPL-2.0-only", SourcePackage: "source.tar.zst"})
	if err != nil {
		t.Fatal(err)
	}
	writeTestTarZst(t, path, []tarEntry{
		{name: "manifest.json", body: string(manifest)},
		{name: "bin/reims-ctl.exe", body: "new control"},
		{name: "qemu/bin/qemu-system-x86_64.exe", body: "new qemu"},
	})
}

func TestRecoverLegacyTarManifest(t *testing.T) {
	for _, receiptID := range []string{"v1", "unknown"} {
		t.Run(receiptID, func(t *testing.T) {
			const id = "v1"
			cfg := config.Config{DataRoot: t.TempDir(), ActiveRuntime: id}
			final := filepath.Join(cfg.RuntimesDir(), id)
			if err := os.MkdirAll(final, 0o755); err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(t.TempDir(), "legacy.tar.zst")
			manifest := `{"commit":"` + receiptID + `","future_field":42}`
			writeTestTarZst(t, archive, []tarEntry{
				{name: "receipts/source.json", body: manifest},
				{name: "manifest.json", typeflag: tar.TypeSymlink, linkname: "receipts/source.json"},
				{name: "bin/reims-ctl.exe", body: "old control"},
				{name: "qemu/bin/qemu-system-x86_64.exe", body: "old qemu"},
			})
			// The earlier installer published the extracted tree even if the receipt
			// was a symlink. Windows without symlink privileges copied its contents.
			if err := extractTarZst(archive, final, make(map[string]struct{})); err != nil {
				t.Fatal(err)
			}
			if receiptID == id {
				active, err := ResolveActive(&cfg)
				if err != nil || active.Dir != final {
					t.Fatalf("legacy installation = %+v, %v", active, err)
				}
			}
			backup := final + replaceSuffix
			if err := os.Rename(final, backup); err != nil {
				t.Fatal(err)
			}
			if err := RecoverReplacements(cfg.RuntimesDir()); err != nil {
				t.Fatal(err)
			}
			if receiptID != id {
				assertRuntimeMarker(t, filepath.Join(backup, "manifest.json"), manifest)
				if _, err := os.Lstat(final); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unknown backup was promoted: %v", err)
				}
				return
			}
			active, err := ResolveActive(&cfg)
			if err != nil || active.Dir != final || active.Commit != id {
				t.Fatalf("restored installation = %+v, %v", active, err)
			}
			assertRuntimeMarker(t, filepath.Join(final, "bin", "reims-ctl.exe"), "old control")
			receipt := filepath.Join(final, "manifest.json")
			assertRuntimeMarker(t, receipt, manifest)
			if info, err := os.Lstat(receipt); err != nil || !info.Mode().IsRegular() || wire2Redirect(info) {
				t.Fatalf("restored manifest is not regular: %v, %v", info, err)
			}
			if _, err := os.Lstat(backup); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("backup remains after recovery: %v", err)
			}
		})
	}
}

func TestReplacementVerifiesLegacyLinkedManifestBeforeRename(t *testing.T) {
	for _, external := range []bool{false, true} {
		name := "relative receipt"
		if external {
			name = "external receipt"
		}
		t.Run(name, func(t *testing.T) {
			cfg := config.Config{DataRoot: t.TempDir()}
			archive := filepath.Join(t.TempDir(), "candidate.tar.zst")
			old := installSelectedFixture(t, &cfg, archive, "v1")
			receipt := filepath.Join(old.Dir, "manifest.json")
			target := filepath.Join(old.Dir, "receipt.json")
			link := "receipt.json"
			if external {
				target = filepath.Join(t.TempDir(), "receipt.json")
				link = target
			}
			if err := os.Rename(receipt, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(link, receipt); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("file symlinks unavailable: %v", err)
				}
				t.Fatal(err)
			}
			writeReplacementArchive(t, archive, "", old.Commit)
			got, err := InstallFromArchive(&cfg, archive, nil)
			if external {
				if got != nil || err == nil || !strings.Contains(err.Error(), "invalid runtime manifest") {
					t.Fatalf("replacement with external receipt = %+v, %v", got, err)
				}
				assertSelectedFixture(t, &cfg, old)
				return
			}
			if err != nil || got.Dir != old.Dir {
				t.Fatalf("replacement with legacy receipt = %+v, %v", got, err)
			}
			assertRuntimeMarker(t, filepath.Join(got.Dir, "bin", "reims-ctl.exe"), "new control")
		})
	}
}
