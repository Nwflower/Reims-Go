package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
)

func fixtureTreeHash(t *testing.T, dir string, names ...string) string {
	t.Helper()
	slices.Sort(names)
	tree := sha256.New()
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		tree.Write(append([]byte(name), 0))
		tree.Write(sum[:])
	}
	return hex.EncodeToString(tree.Sum(nil))
}

func TestBundledWire2SelectsAnEntireVerifiedRuntime(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	root := cfg.RuntimesDir()
	parent := Installed{Kind: DefaultKind, Commit: "1234abc", Dir: filepath.Join(root, "1234abc")}
	childDir := filepath.Join(parent.Dir, "compat", "wire2")
	child := Manifest{Kind: DefaultKind, Commit: wire2Commit[:7], FullCommit: wire2Commit, SuspendCompatID: wire2Commit[:7],
		MetalCommit: wire2Metal, UtilCommit: wire2Util, VendorQemuCommit: wire2QEMU}
	writeFakeRuntime(t, childDir, child)
	manifestSHA, err := fileSHA256(filepath.Join(childDir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	parent.Manifest = Manifest{Commit: parent.Commit, FullCommit: parent.Commit + strings.Repeat("0", 33),
		SchemaVersion: 2, Platform: "windows-x86_64", UpstreamRepo: "https://github.com/reims-go/reims-vgpu",
		Capabilities: []string{wire2Capability}, SHA256: map[string]string{wire2ManifestPath: manifestSHA}}
	writeFakeRuntime(t, parent.Dir, parent.Manifest)
	stock := Installed{Kind: DefaultKind, Commit: stockWire2Commit[:7], Dir: filepath.Join(root, stockWire2Commit[:7]),
		Manifest: Manifest{Commit: stockWire2Commit[:7], FullCommit: stockWire2Commit}}
	writeFakeRuntime(t, stock.Dir, stock.Manifest)
	stockSHA, err := fileSHA256(filepath.Join(stock.Dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	pins := wire2Proofs{manifestSHA, fixtureTreeHash(t, childDir, "bin/reims-ctl.exe", "manifest.json"),
		fixtureTreeHash(t, stock.Dir, "bin/reims-ctl.exe", "manifest.json"), stockSHA}
	if err := pins.verifyPackage(parent.Dir, parent.Manifest); err != nil {
		t.Fatal(err)
	}
	t.Run("third-party host using the official repository path", func(t *testing.T) {
		impostor := parent
		impostor.Manifest.UpstreamRepo = "https://example.test/reims-go/reims-vgpu"
		rows := pins.addRuntimes(&cfg, []Installed{impostor, stock})
		if wire2Provider(rows, "") != nil || len(rows) != 2 {
			t.Fatal("untrusted source supplied a stock compatibility mode")
		}
		if err := pins.verifyPackage(impostor.Dir, impostor.Manifest); err == nil {
			t.Fatal("untrusted source accepted at install")
		}
		impostor.Manifest.UpstreamRepo = "https://git.lzgzxs.xyz/reims-go/reims-vgpu"
		if err := pins.verifyPackage(impostor.Dir, impostor.Manifest); err != nil {
			t.Fatalf("official Gitea origin: %v", err)
		}
		impostor.Manifest.UpstreamRepo = "https://github.com/other-org/reims-vgpu"
		if err := pins.verifyPackage(impostor.Dir, impostor.Manifest); err == nil {
			t.Fatal("accepted a different GitHub organization")
		}
		impostor.Manifest.UpstreamRepo = "https://github.com/Reims-Go/reims-vgpu"
		if err := pins.verifyPackage(impostor.Dir, impostor.Manifest); err != nil {
			t.Fatalf("case-insensitive official GitHub origin: %v", err)
		}
	})
	t.Run("previous wire-2 translator", func(t *testing.T) {
		dir := t.TempDir()
		old := child
		old.MetalCommit = "19090d5f2e60185359200046e0b72e96ce60099a"
		writeFakeRuntime(t, filepath.Join(dir, "compat", "wire2"), old)
		sum, err := fileSHA256(filepath.Join(dir, filepath.FromSlash(wire2ManifestPath)))
		if err != nil {
			t.Fatal(err)
		}
		outer := parent.Manifest
		outer.SHA256 = map[string]string{wire2ManifestPath: sum}
		other := pins
		other.manifestSHA = sum
		if _, err := other.readBundledManifest(dir, outer); err == nil {
			t.Fatal("accepted a child lacking the array-size LOD fix")
		}
	})
	t.Run("external child directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Symlink(filepath.Dir(childDir), filepath.Join(dir, "compat")); err != nil {
			t.Skipf("directory links unavailable: %v", err)
		}
		if _, err := pins.readBundledManifest(dir, parent.Manifest); err == nil {
			t.Fatal("followed a compatibility path outside the package")
		}
	})
	bundledID := parent.Commit + wire2Suffix
	list := pins.addRuntimes(&cfg, []Installed{parent})
	if len(list) != 2 || list[0].BundledWith != "" || list[1].Commit != bundledID || list[1].Active {
		t.Fatalf("single-package listing: %+v", list)
	}
	got, err := pins.activationTarget(list, DefaultKind+"/"+bundledID, "", true)
	if err != nil || got.Dir != childDir || got.Manifest.SuspendCompatID != wire2Commit[:7] || got.BundledWith != parent.Commit {
		t.Fatalf("selected %v, err=%v", got, err)
	}
	t.Setenv("REIMS_CTL_UTIL", "wrong-util")
	t.Setenv("REIMS_CTL_QEMU", "wrong-qemu")
	env := BuildChildEnv(&cfg, *got)
	if !slices.Contains(env, "REIMS_CTL_QEMU="+got.QemuPath()) || !slices.Contains(env, "REIMS_CTL_UTIL="+got.ReimsUtilPath()) ||
		!strings.HasPrefix(got.ControlPath(), childDir+string(os.PathSeparator)) {
		t.Fatalf("mixed runtime programs: %s", got.Dir)
	}

	cfg.ActiveRuntime = stock.Commit
	stock.Active = true
	list = pins.addRuntimes(&cfg, []Installed{parent, stock})
	if lookupSelection(list, bundledID).Active || !lookupSelection(list, stock.Commit).Active {
		t.Fatal("listing silently changed an existing stock selection")
	}
	for _, selector := range []string{stock.Commit, DefaultKind + "/" + stock.Commit} {
		stored, err := pins.storedTarget(list, selector, true)
		if err != nil || stored != lookupSelection(list, stock.Commit) {
			t.Fatalf("stored stock %s changed to %v: %v", selector, stored, err)
		}
	}
	raw, err := pins.activationTarget(list, DefaultKind+"/"+stock.Commit, parent.Commit, true)
	if err != nil || raw != lookupSelection(list, stock.Commit) {
		t.Fatalf("qualified stock did not bypass remapping: %v, %v", raw, err)
	}
	got, err = pins.activationTarget(list, stock.Commit, parent.Commit, false)
	if err != nil || got.Commit != bundledID {
		t.Fatalf("stock alias: %v, %v", got, err)
	}

	if err = os.WriteFile(filepath.Join(childDir, "bin", "reims-ctl.exe"), []byte("corrupt child executable"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = pins.activationTarget(list, stock.Commit, parent.Commit, false); err == nil {
		t.Fatal("tampered child allowed stock to launch")
	}
	if got, err = pins.activationTarget(list, parent.Commit, "", true); err != nil || got.Dir != parent.Dir {
		t.Fatalf("damaged child prevented main profile repair: %v, %v", got, err)
	}
	if err = os.WriteFile(filepath.Join(stock.Dir, "bin", "reims-ctl.exe"), []byte("different stock"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = pins.activationTarget(list, stock.Commit, parent.Commit, true); err == nil || !strings.Contains(err.Error(), stock.Dir) {
		t.Fatalf("unexpected stock verification result: %v", err)
	}
	for _, stored := range []string{stock.Commit, DefaultKind + "/" + stock.Commit} {
		if _, err := pins.storedTarget(list, stored, true); err == nil {
			t.Fatalf("strict launch accepted damaged stock for %q", stored)
		}
	}
	parent.Manifest.Origin = "third-party"
	if got := pins.addRuntimes(&cfg, []Installed{parent}); len(got) != 1 || got[0].providesWire2 {
		t.Fatal("third-party package registered a compatibility mode")
	}
	parent.Manifest.Origin = ""
	delete(parent.Manifest.SHA256, wire2ManifestPath)
	if err := pins.verifyPackage(parent.Dir, parent.Manifest); err == nil {
		t.Fatal("undeclared child manifest was trusted")
	}
}

func TestUnavailableBundledSelectionNeverFallsBackToMain(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir(), ActiveRuntime: "1234abc-wire2"}
	dir := filepath.Join(cfg.RuntimesDir(), "1234abc")
	writeFakeRuntime(t, dir, Manifest{Commit: "1234abc"})
	if _, err := ResolveActive(&cfg); !errors.Is(err, ErrNoActiveRuntime) {
		t.Fatalf("missing mode selected a different runtime: %v", err)
	}
	if _, err := Remove(&cfg, "1234abc"); !errors.Is(err, ErrRemoveActive) {
		t.Fatalf("removed parent of selected mode: %v", err)
	}
	plain := filepath.Join(t.TempDir(), "parent.tar.zst")
	writeTestTarZst(t, plain, []tarEntry{
		{name: "manifest.json", body: `{"commit":"1234abc"}`},
		{name: "bin/reims-ctl.exe", body: "ctl"},
		{name: "qemu/bin/qemu-system-x86_64.exe", body: "qemu"},
	})
	if _, err := InstallFromArchive(&cfg, plain); !errors.Is(err, ErrRemoveActive) {
		t.Fatalf("replaced the active compatibility provider with a package lacking the mode: %v", err)
	}
	cfg.ActiveRuntime = ""
	got, err := ResolveActive(&cfg)
	if err != nil || got.Dir != dir {
		t.Fatalf("single physical runtime no longer defaults to main: %v, %v", got, err)
	}
}

func TestWire2ReservedSelectionCannotBeInstalledAsAPackage(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	archive := filepath.Join(t.TempDir(), "standalone.tar.zst")
	writeTestTarZst(t, archive, []tarEntry{{name: "manifest.json", body: `{"commit":"1234abc-wire2"}`}})
	if _, err := InstallFromArchive(&cfg, archive); err == nil {
		t.Fatal("accepted a physical package under a reserved compatibility ID")
	}
}

func TestRemoveOtherRuntimesWithBrokenWire2Files(t *testing.T) {
	for _, selected := range []string{stockWire2Commit[:7], "1234abc-wire2"} {
		t.Run(selected, func(t *testing.T) {
			cfg := config.Config{DataRoot: t.TempDir(), ActiveRuntime: selected}
			root := cfg.RuntimesDir()
			writeFakeRuntime(t, filepath.Join(root, stockWire2Commit[:7]), Manifest{Commit: stockWire2Commit[:7], FullCommit: stockWire2Commit})
			writeFakeRuntime(t, filepath.Join(root, "1234abc"), Manifest{Commit: "1234abc", FullCommit: "1234abc" + strings.Repeat("0", 33),
				SchemaVersion: 2, Platform: "windows-x86_64", UpstreamRepo: "https://github.com/reims-go/reims-vgpu", Capabilities: []string{wire2Capability}})
			writeFakeRuntime(t, filepath.Join(root, "other"), Manifest{Commit: "other"})
			if _, err := Remove(&cfg, "other"); err != nil {
				t.Fatalf("failed to remove an unrelated runtime: %v", err)
			}
			if selected == stockWire2Commit[:7] {
				if _, err := Remove(&cfg, "1234abc"); err != nil {
					t.Fatalf("failed to remove inactive damaged provider: %v", err)
				}
				if _, err := Remove(&cfg, stockWire2Commit[:7]); !errors.Is(err, ErrRemoveActive) {
					t.Fatalf("removed selected stock: %v", err)
				}
			} else {
				if _, err := Remove(&cfg, "1234abc"); !errors.Is(err, ErrRemoveActive) {
					t.Fatalf("removed explicitly selected mode's owner: %v", err)
				}
				if _, err := ResolveActive(&cfg); !errors.Is(err, ErrNoActiveRuntime) {
					t.Fatalf("missing mode fell back to another runtime: %v", err)
				}
			}
		})
	}
}

func TestOrdinaryArchiveInstallAndReplaceDoNotNeedAReadableSelection(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	if err := os.Mkdir(filepath.Join(cfg.DataRoot, "reims-go.json"), 0700); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "ordinary.tar.zst")
	writeTestTarZst(t, archive, []tarEntry{
		{name: "manifest.json", body: `{"commit":"candidate"}`},
		{name: "bin/reims-ctl.exe", body: "ctl"},
		{name: "qemu/bin/qemu-system-x86_64.exe", body: "qemu"},
	})
	for range 2 {
		got, err := InstallFromArchive(&cfg, archive)
		if err != nil || got.Commit != "candidate" {
			t.Fatalf("archive installation should succeed before activation: %v, %v", got, err)
		}
	}
}

func TestReplacementUsesSavedModeWhenExistingReceiptIsMissingOrBroken(t *testing.T) {
	for _, receipt := range []string{"missing", "malformed"} {
		t.Run(receipt, func(t *testing.T) {
			const id = "1234abc"
			cfg := config.Config{DataRoot: t.TempDir(), ActiveRuntime: "other"}
			dir := filepath.Join(cfg.RuntimesDir(), id)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if receipt == "malformed" {
				if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte("{"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			marker := filepath.Join(dir, "old-installation")
			if err := os.WriteFile(marker, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(t.TempDir(), "replacement.tar.zst")
			writeTestTarZst(t, archive, []tarEntry{
				{name: "manifest.json", body: `{"commit":"1234abc"}`},
				{name: "bin/reims-ctl.exe", body: "ctl"},
				{name: "qemu/bin/qemu-system-x86_64.exe", body: "qemu"},
			})
			saved := cfg
			saved.ActiveRuntime = DefaultKind + "/" + id + wire2Suffix
			if err := config.Save("", &saved); err != nil {
				t.Fatal(err)
			}
			if _, err := InstallFromArchive(&cfg, archive); !errors.Is(err, ErrRemoveActive) {
				t.Fatalf("overwrote disk-selected provider: %v", err)
			}
			if _, err := os.Stat(marker); err != nil {
				t.Fatalf("prior files lost: %v", err)
			}
			if err := os.WriteFile(filepath.Join(cfg.DataRoot, "reims-go.json"), []byte("{"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := InstallFromArchive(&cfg, archive); err == nil {
				t.Fatal("ambiguous existing installation was replaced without a readable selection")
			}
			if _, err := os.Stat(marker); err != nil {
				t.Fatalf("existing data lost on selection read error: %v", err)
			}
			cfg.ActiveRuntime = id + wire2Suffix
			saved.ActiveRuntime = "other"
			if err := config.Save("", &saved); err != nil {
				t.Fatal(err)
			}
			if _, err := InstallFromArchive(&cfg, archive); err != nil {
				t.Fatalf("old in-memory selection blocked repair: %v", err)
			}
		})
	}
}

func TestWire2TreeRejectsExtraFilesAndLinks(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "ctl")
	if err := os.WriteFile(file, []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	expected := fixtureTreeHash(t, dir, "ctl")
	if err := verifyWire2Tree(dir, expected, false); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(dir, "extra.dll")
	if err := os.WriteFile(extra, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyWire2Tree(dir, expected, false); err == nil {
		t.Fatal("unexpected DLL accepted")
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	t.Run("same size and timestamp", func(t *testing.T) {
		if err := verifyWire2Tree(dir, expected, false); err != nil {
			t.Fatal(err)
		}
		old, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("no"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, old.ModTime(), old.ModTime()); err != nil {
			t.Fatal(err)
		}
		if err := verifyWire2Tree(dir, expected, true); err == nil {
			t.Fatal("byte verification accepted edited content")
		}
		if err := os.WriteFile(file, []byte("ok"), 0600); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("strict ignores cached change time", func(t *testing.T) {
		if err := verifyWire2Tree(dir, expected, false); err != nil {
			t.Fatal(err)
		}
		old, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("no"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, old.ModTime(), old.ModTime()); err != nil {
			t.Fatal(err)
		}
		// Simulate an in-place edit completed within the same NTFS ChangeTime tick.
		f, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		nowChanged := wire2ChangeTime(f)
		f.Close()
		entry, ok := verifiedWire2Trees.Load(dir)
		if !ok {
			t.Fatal("missing wire-2 verification cache entry")
		}
		state := entry.(*verifiedWire2Tree)
		state.mu.Lock()
		proof := state.files["ctl"]
		proof.changed = nowChanged
		state.files["ctl"] = proof
		state.mu.Unlock()
		if err := verifyWire2Tree(dir, expected, true); err == nil {
			t.Fatal("strict verification trusted cached digest with matching change time")
		}
		if err := os.WriteFile(file, []byte("ok"), 0600); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		if err := os.Symlink(file, extra); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if err := verifyWire2Tree(dir, expected, true); err == nil {
			t.Fatal("symlink accepted inside compatibility profile")
		}
	})
}
