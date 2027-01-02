package runtime

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Nwflower/reims-go/pkg/drivertest/graphics"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func TestFyRunInstallOnlyRequiresGraphicsWhenAdvertised(t *testing.T) {
	cfg := &config.Config{DataRoot: t.TempDir()}
	const id = "abc1234"
	path := filepath.Join(t.TempDir(), "engine.tar.zst")
	exe := filepath.ToSlash(executablePath("", "bin", "fyrun"))
	m := Manifest{
		Kind: FyRunKind, Commit: id, RuntimeAPI: FyRunRuntimeAPI, Platform: HostRuntimePlatform(),
		License: "AGPL-3.0-only", SourcePackage: "fyrun-src-" + id + ".tar.gz",
		SHA256: map[string]string{exe: sha256Hex("binary")},
	}
	install := func() (*Installed, error) {
		t.Helper()
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		writeTestTarZst(t, path, []tarEntry{
			{name: "engine/manifest.json", body: string(data)},
			{name: "engine/" + exe, body: "binary", mode: 0755},
		})
		return InstallFromArchive(cfg, path)
	}
	if inst, err := install(); err != nil || inst.CheckFyRun() != nil {
		t.Fatalf("base package: %+v, %v", inst, err)
	}
	m.Capabilities = []string{FyRunMacOSCapability}
	if _, err := install(); err == nil {
		t.Fatal("accepted incomplete Q35 replacement")
	}
	if inst, err := ResolveForKind(cfg, FyRunKind); err != nil || inst.Manifest.HasCapability(FyRunMacOSCapability) {
		t.Fatalf("failed replacement disturbed original runtime: %+v, %v", inst, err)
	}
}

func TestFyRunGuestCapabilitiesAndLaunch(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir(), ActiveRuntime: "legacy", QEMUASLR: true}
	writeFakeRuntime(t, filepath.Join(cfg.RuntimesDir(), "legacy"), Manifest{Commit: "legacy"})
	for _, commit := range []string{"first", "second"} {
		dir := filepath.Join(cfg.RuntimesDir(), FyRunKind, commit)
		writeFakeRuntime(t, dir, Manifest{Kind: FyRunKind, Commit: commit, RuntimeAPI: FyRunRuntimeAPI})
		if err := os.WriteFile(executablePath(dir, "bin", "fyrun"), []byte("engine"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	selectFyRun := func(id string) {
		t.Helper()
		if err := ActivateForKind(t.Context(), &cfg, FyRunKind, id, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := Activate(t.Context(), &cfg, "second", nil); err != nil || cfg.ActiveRuntime != "legacy" {
		t.Fatalf("remote FyRun activation changed the default: %q, %v", cfg.ActiveRuntime, err)
	}
	snap, err := LoadSnapshot(&cfg)
	if err != nil || snap.FyRun == nil || snap.FyRun.Commit != "second" || snap.Active == nil || snap.Active.Commit != "legacy" {
		t.Fatalf("independent selection: %+v, %v", snap, err)
	}
	inst := *snap.FyRun
	var warnings bytes.Buffer
	if err := CheckLaunch(t.Context(), cfg, inst, &warnings); err != nil || warnings.Len() != 0 {
		t.Fatalf("base FyRun launch with QEMU preference: %v, warnings %q", err, &warnings)
	}
	if err := os.Mkdir(filepath.Join(inst.Dir, "share"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, payload string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(inst.Dir, name), []byte(payload), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("bin/reims_vgpu_c.dll", "graphics")
	inst.Manifest.Capabilities = []string{FyRunMacOSCapability}
	if inst.CheckFyRunMacOS() == nil {
		t.Fatal("accepted missing ROM")
	}
	write("share/ReimsGraphics.rom", "")
	if inst.CheckFyRunMacOS() == nil {
		t.Fatal("accepted empty ROM")
	}
	write("share/ReimsGraphics.rom", "ROM")
	if inst.CheckFyRunMacOS() == nil {
		t.Fatal("accepted missing x86 graphics drivers")
	}
	graphics.Write(t, inst.Dir, "v1")
	if err := inst.CheckFyRunMacOS(); (err == nil) != (HostRuntimePlatform() == "windows-x86_64") {
		t.Fatalf("complete Q35 payload on %s: %v", HostRuntimePlatform(), err)
	}
	inst.Manifest.Capabilities = []string{FyRunArm64MacOSCapability}
	if err := inst.CheckFyRunArm64MacOS(); (err == nil) != (HostRuntimePlatform() == "windows-x86_64") {
		t.Fatalf("ARM64 vmapple capability on %s: %v", HostRuntimePlatform(), err)
	}
	inst.Manifest.Capabilities = nil
	if inst.CheckFyRunMacOS() == nil || inst.CheckFyRunArm64MacOS() == nil || inst.CheckFyRun() != nil {
		t.Fatal("undeclared macOS support should leave the base engine usable")
	}
	selectFyRun("first")
	var coded *i18n.CodedError
	if err := CheckLaunch(t.Context(), cfg, inst, nil); !errors.As(err, &coded) || coded.Code != "E_RUNTIME_CHANGED" {
		t.Fatalf("superseded FyRun launch: %v", err)
	}
}

func TestFyRunRemoteVerifiesMatchingBundle(t *testing.T) {
	if HostRuntimePlatform() == "" {
		t.Skip("no portable FyRun bundle for this host")
	}
	const commit = "abc1234"
	base := "fyrun-runtime-" + HostRuntimePlatform() + "-" + commit
	archive := []byte("FyRun bundle")
	sum := sha256.Sum256(archive)
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	defer srv.Close()
	mux.HandleFunc("/repos/"+FyRunReleasesRepo+"/releases", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `[{"tag_name":"fyrun-runtime-abc1234","prerelease":true,"assets":[
			{"name":"fyrun-src-abc1234.tar.gz","browser_download_url":"%[1]s/src"},
			{"name":"%[2]s.zip","browser_download_url":"%[1]s/zip"},
			{"name":"%[2]s.tar.zst","browser_download_url":"%[1]s/tar"},
			{"name":"SHA256SUMS.txt","browser_download_url":"%[1]s/sums"}]},
			{"tag_name":"runtime-other","assets":[
			{"name":"fyrun-src-abc1234.tar.gz","browser_download_url":"%[1]s/src"},
			{"name":"fyrun-runtime-%[3]s-other.zip","browser_download_url":"%[1]s/zip"},
			{"name":"SHA256SUMS.txt","browser_download_url":"%[1]s/sums"}]}]`, srv.URL, base, HostRuntimePlatform())
	})
	mux.HandleFunc("/zip", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(archive) })
	mux.HandleFunc("/sums", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%x  %s.zip\n", sum, base)
	})
	src := Source{APIBase: srv.URL, Repo: DefaultReleasesRepo, Kind: FyRunKind, Client: srv.Client()}
	if only, err := src.ListRemote(t.Context(), false); err != nil || len(only) != 1 || only[0].Commit != commit || only[0].Channel != ChannelAlpha {
		t.Fatalf("stable channel without a stable FyRun: %+v, %v", only, err)
	}
	src.Kind, src.Repo = "", FyRunReleasesRepo
	items, err := src.ListRemote(t.Context(), true)
	if err != nil || len(items) != 1 || items[0].Kind != FyRunKind || items[0].ArchiveName != base+".zip" {
		t.Fatalf("FyRun selection: %+v, %v", items, err)
	}
	path, err := src.Download(t.Context(), items[0], t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, archive) {
		t.Fatalf("download = %q, %v", data, err)
	}
}

func TestRemoveSupersededLegacyRuntimeWhenFyRunMacOSReady(t *testing.T) {
	if HostRuntimePlatform() != "windows-x86_64" {
		t.Skip("Windows x64 FyRun supersession test")
	}
	cfg := config.Config{DataRoot: t.TempDir(), ActiveRuntime: "82da699"}
	if err := config.Save("", &cfg); err != nil {
		t.Fatal(err)
	}
	writeFakeRuntime(t, filepath.Join(cfg.RuntimesDir(), "82da699"), Manifest{Commit: "82da699"})
	fyDir := filepath.Join(cfg.RuntimesDir(), FyRunKind, "8a4f9f9")
	writeFakeRuntime(t, fyDir, Manifest{
		Kind: FyRunKind, Commit: "8a4f9f9", RuntimeAPI: FyRunRuntimeAPI,
		Platform: "windows-x86_64", Capabilities: []string{FyRunMacOSCapability},
	})
	if err := os.MkdirAll(filepath.Join(fyDir, "share"), 0o700); err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string]string{
		"bin/fyrun.exe":           "engine",
		"bin/reims_vgpu_c.dll":    "gpu",
		"share/ReimsGraphics.rom": "rom",
	} {
		if err := os.WriteFile(filepath.Join(fyDir, filepath.FromSlash(rel)), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	graphics.Write(t, fyDir, "v1")
	if err := ActivateForKind(t.Context(), &cfg, FyRunKind, "8a4f9f9", nil); err != nil {
		t.Fatal(err)
	}
	removed, err := Remove(&cfg, "82da699")
	if err != nil {
		t.Fatalf("Remove superseded legacy runtime failed: %v", err)
	}
	if removed.Commit != "82da699" || cfg.ActiveRuntime != "" {
		t.Fatalf("unexpected state after removal: removed=%+v active=%q", removed, cfg.ActiveRuntime)
	}
	saved, err := config.LoadExisting(filepath.Join(cfg.DataRoot, "reims-go.json"))
	if err != nil || saved.ActiveRuntime != "" {
		t.Fatalf("saved config should clear legacy ActiveRuntime: %+v, %v", saved, err)
	}
}

func TestFyRunArm64RestoreInstallRequiresCompletePayload(t *testing.T) {
	if HostRuntimePlatform() != "windows-x86_64" {
		t.Skip("Windows x64 ARM64 restore bundle check")
	}
	cfg := &config.Config{DataRoot: t.TempDir()}
	const id = "arm6401"
	archivePath := filepath.Join(t.TempDir(), "fyrun-arm64.tar.zst")

	fullFiles := map[string]string{
		"bin/fyrun.exe":                                               "engine",
		"bin/reims_vgpu_c.dll":                                        "gpu",
		"bin/reims-restore.exe":                                       "restore",
		"share/arm64/ReimsGraphics.elf":                               "\x7fELF-gfx",
		"share/arm64/Graft-arm64e.kext/Contents/Info.plist":           "<plist/>",
		"share/arm64/Graft-arm64e.kext/Contents/MacOS/Graft":          "macho",
		"share/arm64/ReimsGraphics.kext/Contents/Info.plist":          "<plist/>",
		"share/arm64/ReimsGraphics.kext/Contents/MacOS/ReimsGraphics": "macho",
		"share/arm64/RgfxGate.kext/Contents/Info.plist":               "<plist/>",
		"share/arm64/RgfxGate.kext/Contents/MacOS/RgfxGate":           "macho",
	}

	buildAndInstall := func(files map[string]string) (*Installed, error) {
		t.Helper()
		sums := make(map[string]string, len(files))
		entries := make([]tarEntry, 0, len(files)+1)
		for rel, body := range files {
			sums[rel] = sha256Hex(body)
			entries = append(entries, tarEntry{name: "engine/" + rel, body: body, mode: 0o644})
		}
		m := Manifest{
			Kind:          FyRunKind,
			Commit:        id,
			RuntimeAPI:    FyRunRuntimeAPI,
			Platform:      HostRuntimePlatform(),
			License:       "AGPL-3.0-only",
			SourcePackage: "fyrun-src-" + id + ".tar.gz",
			Capabilities:  []string{FyRunArm64MacOSCapability, FyRunArm64RestoreCapability},
			SHA256:        sums,
		}
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, tarEntry{name: "engine/manifest.json", body: string(raw), mode: 0o644})
		writeTestTarZst(t, archivePath, entries)
		return InstallFromArchive(cfg, archivePath)
	}

	inst, err := buildAndInstall(fullFiles)
	if err != nil {
		t.Fatalf("complete arm64-macos-restore bundle rejected: %v", err)
	}
	if err := inst.CheckFyRunArm64Restore(); err != nil {
		t.Fatalf("CheckFyRunArm64Restore failed on complete bundle: %v", err)
	}

	for _, omit := range []string{
		"bin/reims-restore.exe",
		"share/arm64/ReimsGraphics.elf",
		"share/arm64/RgfxGate.kext/Contents/MacOS/RgfxGate",
	} {
		incomplete := make(map[string]string, len(fullFiles)-1)
		for k, v := range fullFiles {
			if k != omit {
				incomplete[k] = v
			}
		}
		if _, err := buildAndInstall(incomplete); err == nil {
			t.Fatalf("incomplete bundle missing %s was accepted", omit)
		}
	}
}

func TestReplaceFyRunCleansPartialBackupAndRejectsForeignBackup(t *testing.T) {
	root := t.TempDir()
	kindDir := filepath.Join(root, FyRunKind)
	finalDir := filepath.Join(kindDir, "8a4f9f9")
	backupDir := finalDir + replaceBackupSuffix
	if err := os.MkdirAll(filepath.Join(backupDir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupDir, "bin", "reims_vgpu_c.dll"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{
		"bin/reims-restore.exe",
		"share/arm64/ReimsGraphics.elf",
		"share/arm64/Graft-arm64e.kext/Contents/Info.plist",
		"share/arm64/Graft-arm64e.kext/Contents/MacOS/Graft",
		"share/arm64/ReimsGraphics.kext/Contents/Info.plist",
		"share/arm64/ReimsGraphics.kext/Contents/MacOS/ReimsGraphics",
		"share/arm64/RgfxGate.kext/Contents/Info.plist",
		"share/arm64/RgfxGate.kext/Contents/MacOS/RgfxGate",
	} {
		dst := filepath.Join(backupDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte("arm64-partial"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bundleDir := filepath.Join(t.TempDir(), "bundle")
	writeFakeRuntime(t, bundleDir, Manifest{SchemaVersion: 2, Kind: FyRunKind, Commit: "8a4f9f9"})
	if err := replaceRuntimeDirectory(bundleDir, finalDir, "8a4f9f9", FyRunKind); err != nil {
		t.Fatalf("expected partial FyRun backup without manifest to be cleaned: %v", err)
	}
	if _, err := os.Stat(backupDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial backup still exists: %v", err)
	}

	// Foreign files inside .replace.tmp must still be rejected.
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupDir, "user.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundleDir2 := filepath.Join(t.TempDir(), "bundle2")
	writeFakeRuntime(t, bundleDir2, Manifest{SchemaVersion: 2, Kind: FyRunKind, Commit: "8a4f9f9"})
	if err := replaceRuntimeDirectory(bundleDir2, finalDir, "8a4f9f9", FyRunKind); err == nil {
		t.Fatal("expected foreign file in .replace.tmp to be rejected")
	}
}

func TestFyRunStableChannelPrefersStableReleases(t *testing.T) {
	if HostRuntimePlatform() == "" {
		t.Skip("no portable FyRun bundle for this host")
	}
	release := func(commit, published string, prerelease bool) string {
		return fmt.Sprintf(`{"tag_name":"fyrun-runtime-%[1]s","published_at":%[2]q,"prerelease":%[3]t,"assets":[
			{"name":"fyrun-src-%[1]s.tar.gz","browser_download_url":"u"},
			{"name":"fyrun-runtime-%[4]s-%[1]s.zip","browser_download_url":"u"},
			{"name":"SHA256SUMS.txt","browser_download_url":"u"}]}`, commit, published, prerelease, HostRuntimePlatform())
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "[%s,%s]", release("bbb2222", "2027-02-01T00:00:00Z", true), release("aaa1111", "2027-01-01T00:00:00Z", false))
	}))
	defer srv.Close()
	src := Source{APIBase: srv.URL, Kind: FyRunKind, Client: srv.Client()}
	if list, err := src.ListRemote(t.Context(), false); err != nil || len(list) != 1 || list[0].Commit != "aaa1111" {
		t.Fatalf("stable channel: %+v, %v", list, err)
	}
	if list, err := src.ListRemote(t.Context(), true); err != nil || len(list) != 2 || list[0].Commit != "bbb2222" {
		t.Fatalf("alpha channel: %+v, %v", list, err)
	}
}
