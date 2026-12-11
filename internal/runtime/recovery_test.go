package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
)

func writeCompleteFakeRuntime(t *testing.T, dir string, m Manifest) {
	t.Helper()
	writeFakeRuntime(t, dir, m)
	qemu := filepath.Join(dir, "qemu", "bin", "qemu-system-x86_64.exe")
	if err := os.MkdirAll(filepath.Dir(qemu), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(qemu, []byte("qemu"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInstallFromArchiveValidatesRequiredFilesBeforeReplace(t *testing.T) {
	t.Run("default_kind_missing_or_empty_preserves_existing", func(t *testing.T) {
		cfg := &config.Config{DataRoot: t.TempDir()}
		existingDir := filepath.Join(cfg.RuntimesDir(), "abc1234")
		writeFakeRuntime(t, existingDir, Manifest{Commit: "abc1234"})
		sentinel := filepath.Join(existingDir, "sentinel.txt")
		if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}

		missingArchive := filepath.Join(t.TempDir(), "missing.tar.zst")
		writeTestTarZst(t, missingArchive, []tarEntry{
			{name: "manifest.json", body: `{"commit":"abc1234"}`},
			{name: "bin/reims-ctl.exe", body: "ctl"},
		})
		if _, err := InstallFromArchive(cfg, missingArchive); err == nil || !strings.Contains(err.Error(), "qemu-system-x86_64.exe") {
			t.Fatalf("expected missing qemu error, got %v", err)
		}

		emptyArchive := filepath.Join(t.TempDir(), "empty.tar.zst")
		writeTestTarZst(t, emptyArchive, []tarEntry{
			{name: "manifest.json", body: `{"commit":"abc1234"}`},
			{name: "bin/reims-ctl.exe", body: "ctl"},
			{name: "qemu/bin/qemu-system-x86_64.exe", body: ""},
		})
		if _, err := InstallFromArchive(cfg, emptyArchive); err == nil || !strings.Contains(err.Error(), "is empty") {
			t.Fatalf("expected empty required file error, got %v", err)
		}

		if got, err := os.ReadFile(sentinel); err != nil || string(got) != "keep" {
			t.Fatalf("existing runtime was overwritten by invalid archive: %q, %v", got, err)
		}
	})

	t.Run("stambha_kind_requires_all_six_files", func(t *testing.T) {
		cfg := &config.Config{DataRoot: t.TempDir()}
		bad := filepath.Join(t.TempDir(), "stambha-bad.tar.zst")
		writeTestTarZst(t, bad, []tarEntry{
			{name: "manifest.json", body: `{"commit":"arm1","kind":"stambha-hosted","license":"GPL-2.0","source_package":"https://example.com/src.tar.gz"}`},
			{name: "bin/stambha-engine.exe", body: "eng"},
		})
		if _, err := InstallFromArchive(cfg, bad); err == nil || !strings.Contains(err.Error(), "stambha-hosted") {
			t.Fatalf("expected stambha missing required file error, got %v", err)
		}

		good := filepath.Join(t.TempDir(), "stambha-good.tar.zst")
		writeTestTarZst(t, good, []tarEntry{
			{name: "manifest.json", body: `{"commit":"arm1","kind":"stambha-hosted","license":"GPL-2.0","source_package":"https://example.com/src.tar.gz"}`},
			{name: "bin/stambha-engine.exe", body: "eng"},
			{name: "qemu/bin/qemu-system-x86_64.exe", body: "qemu"},
			{name: "qemu/bin/qemu-img.exe", body: "img"},
			{name: "firmware/stambha.efi", body: "efi"},
			{name: "firmware/edk2-code.fd", body: "code"},
			{name: "firmware/edk2-vars.fd", body: "vars"},
		})
		inst, err := InstallFromArchive(cfg, good)
		if err != nil || inst.Commit != "arm1" || inst.Kind != StambhaKind {
			t.Fatalf("valid stambha archive failed: %+v, %v", inst, err)
		}
	})

	t.Run("unregistered_external_kind_fails_closed", func(t *testing.T) {
		cfg := &config.Config{DataRoot: t.TempDir()}
		archive := filepath.Join(t.TempDir(), "unknown.tar.zst")
		writeTestTarZst(t, archive, []tarEntry{
			{name: "manifest.json", body: `{"commit":"ext1","kind":"unregistered-kind","license":"MIT","source_package":"https://example.com/src.tar.gz"}`},
		})
		if _, err := InstallFromArchive(cfg, archive); err == nil || !strings.Contains(err.Error(), "not registered") {
			t.Fatalf("expected fail-closed error for unregistered kind, got %v", err)
		}
	})

	t.Run("unsafe_commit_segments_rejected", func(t *testing.T) {
		for _, seg := range []string{".", "abc.", "abc.tmp", "abc.replace.tmp", "CON", "nul", "NUL.txt", "COM1", "lpt9.json"} {
			if isSafeRuntimeSegment(seg) {
				t.Errorf("isSafeRuntimeSegment(%q) = true, want false", seg)
			}
		}
	})
}

func TestRecoverReplacementsRestoresInterruptedAndCleansStaleBackups(t *testing.T) {
	root := t.TempDir()
	// 1. Default-kind interrupted replacement (target missing -> restored).
	interrupted := filepath.Join(root, "abc1234"+replaceBackupSuffix)
	writeFakeRuntime(t, interrupted, Manifest{Commit: "abc1234"})

	// 2. Default-kind stale backup (complete valid target already exists -> backup removed).
	active := filepath.Join(root, "def5678")
	writeCompleteFakeRuntime(t, active, Manifest{Commit: "def5678"})
	stale := active + replaceBackupSuffix
	writeCompleteFakeRuntime(t, stale, Manifest{Commit: "def5678"})

	// 3. External kind interrupted replacement.
	extInterrupted := filepath.Join(root, StambhaKind, "arm1"+replaceBackupSuffix)
	writeFakeRuntime(t, extInterrupted, Manifest{Commit: "arm1", Kind: StambhaKind})

	// 4. Unrelated install-*.tmp directory is ignored cleanly.
	tmpStage := filepath.Join(root, "install-xyz.tmp")
	if err := os.MkdirAll(tmpStage, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := RecoverReplacements(root); err != nil {
		t.Fatalf("RecoverReplacements failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(root, "abc1234", "manifest.json")); err != nil {
		t.Fatalf("interrupted default backup was not restored: %v", err)
	}
	if _, err := os.Lstat(interrupted); !os.IsNotExist(err) {
		t.Fatalf("interrupted backup dir still present: %v", err)
	}
	if _, err := os.Stat(filepath.Join(active, "manifest.json")); err != nil {
		t.Fatalf("active runtime damaged: %v", err)
	}
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale backup was not cleaned: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, StambhaKind, "arm1", "manifest.json")); err != nil {
		t.Fatalf("external kind interrupted backup was not restored: %v", err)
	}
	if _, err := os.Stat(tmpStage); err != nil {
		t.Fatalf("install-*.tmp should not be deleted by replacement recovery: %v", err)
	}
}

func TestRecoverReplacementsPreservesAmbiguousAndIgnoresUnidentifiedBackups(t *testing.T) {
	t.Run("stray_file_at_target_preserves_backup", func(t *testing.T) {
		root := t.TempDir()
		backup := filepath.Join(root, "abc1234"+replaceBackupSuffix)
		writeFakeRuntime(t, backup, Manifest{Commit: "abc1234"})
		stray := filepath.Join(root, "abc1234")
		if err := os.WriteFile(stray, []byte("not-a-dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := RecoverReplacements(root)
		if err == nil || !strings.Contains(err.Error(), "ambiguous runtime replacement") {
			t.Fatalf("expected ambiguous replacement error, got %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(backup, "manifest.json")); statErr != nil {
			t.Fatalf("backup was deleted despite invalid target: %v", statErr)
		}
		if got, rerr := os.ReadFile(stray); rerr != nil || string(got) != "not-a-dir" {
			t.Fatalf("stray target modified: %q, %v", got, rerr)
		}
	})

	t.Run("empty_dir_at_target_preserves_backup", func(t *testing.T) {
		root := t.TempDir()
		backup := filepath.Join(root, "abc1234"+replaceBackupSuffix)
		writeFakeRuntime(t, backup, Manifest{Commit: "abc1234"})
		emptyTarget := filepath.Join(root, "abc1234")
		if err := os.MkdirAll(emptyTarget, 0o755); err != nil {
			t.Fatal(err)
		}
		err := RecoverReplacements(root)
		if err == nil || !strings.Contains(err.Error(), "ambiguous runtime replacement") {
			t.Fatalf("expected ambiguous replacement error for empty target dir, got %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(backup, "manifest.json")); statErr != nil {
			t.Fatalf("backup was deleted despite empty target dir: %v", statErr)
		}
	})

	t.Run("incomplete_target_missing_required_exe_preserves_backup_and_reinstall_heals", func(t *testing.T) {
		cfg := &config.Config{DataRoot: t.TempDir()}
		root := cfg.RuntimesDir()
		backup := filepath.Join(root, "abc1234"+replaceBackupSuffix)
		writeCompleteFakeRuntime(t, backup, Manifest{Commit: "abc1234"})
		// Target has manifest.json and reims-ctl.exe, but lacks qemu-system-x86_64.exe.
		incompleteTarget := filepath.Join(root, "abc1234")
		writeFakeRuntime(t, incompleteTarget, Manifest{Commit: "abc1234"})

		err := RecoverReplacements(root)
		if !errors.Is(err, ErrAmbiguousReplacement) {
			t.Fatalf("expected ErrAmbiguousReplacement for incomplete target, got %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(backup, "qemu", "bin", "qemu-system-x86_64.exe")); statErr != nil {
			t.Fatalf("usable backup was deleted despite incomplete target: %v", statErr)
		}

		// Reinstalling a valid archive for the same commit must self-heal rather than stay bricked.
		good := filepath.Join(t.TempDir(), "abc1234.tar.zst")
		writeTestTarZst(t, good, []tarEntry{
			{name: "manifest.json", body: `{"commit":"abc1234"}`},
			{name: "bin/reims-ctl.exe", body: "ctl-new"},
			{name: "qemu/bin/qemu-system-x86_64.exe", body: "qemu-new"},
		})
		if _, err := InstallFromArchive(cfg, good); err != nil {
			t.Fatalf("reinstall over ambiguous pair failed: %v", err)
		}
		if got, err := os.ReadFile(filepath.Join(incompleteTarget, "qemu", "bin", "qemu-system-x86_64.exe")); err != nil || string(got) != "qemu-new" {
			t.Fatalf("reinstalled runtime missing new qemu binary: %q, %v", got, err)
		}
		if _, err := os.Lstat(backup); !os.IsNotExist(err) {
			t.Fatalf("stale backup should be cleaned after successful reinstall, got %v", err)
		}
	})

	t.Run("unidentified_replace_tmp_without_manifest_ignored", func(t *testing.T) {
		root := t.TempDir()
		randomDir := filepath.Join(root, "notes"+replaceBackupSuffix)
		if err := os.MkdirAll(randomDir, 0o755); err != nil {
			t.Fatal(err)
		}
		sentinel := filepath.Join(randomDir, "user.txt")
		if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := RecoverReplacements(root); err != nil {
			t.Fatalf("RecoverReplacements failed on unidentified dir: %v", err)
		}
		if got, err := os.ReadFile(sentinel); err != nil || string(got) != "keep" {
			t.Fatalf("unidentified .replace.tmp directory was modified: %q, %v", got, err)
		}
	})

	t.Run("ambiguous_pair_does_not_block_other_recoveries_and_remove_cleans_backup", func(t *testing.T) {
		cfg := &config.Config{DataRoot: t.TempDir()}
		root := cfg.RuntimesDir()

		// Ambiguous commit "aaa1111" (damaged target + valid backup).
		ambBackup := filepath.Join(root, "aaa1111"+replaceBackupSuffix)
		writeCompleteFakeRuntime(t, ambBackup, Manifest{Commit: "aaa1111"})
		ambTarget := filepath.Join(root, "aaa1111")
		if err := os.MkdirAll(ambTarget, 0o755); err != nil {
			t.Fatal(err)
		}

		// Healthy interrupted commit "zzz9999" (missing target + valid backup).
		okBackup := filepath.Join(root, "zzz9999"+replaceBackupSuffix)
		writeCompleteFakeRuntime(t, okBackup, Manifest{Commit: "zzz9999"})

		err := RecoverReplacements(root)
		if !errors.Is(err, ErrAmbiguousReplacement) {
			t.Fatalf("expected ErrAmbiguousReplacement, got %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(root, "zzz9999", "manifest.json")); statErr != nil {
			t.Fatalf("healthy runtime zzz9999 was not recovered despite earlier ambiguous pair: %v", statErr)
		}

		// Removing ambiguous commit "aaa1111" must delete both target and backup so it never resurrects.
		if _, rerr := Remove(cfg, "aaa1111"); rerr != nil {
			t.Fatalf("Remove on ambiguous runtime failed: %v", rerr)
		}
		if err := RecoverReplacements(root); err != nil {
			t.Fatalf("RecoverReplacements after removing ambiguous runtime failed: %v", err)
		}
		if _, statErr := os.Lstat(ambTarget); !os.IsNotExist(statErr) {
			t.Fatalf("removed ambiguous runtime resurrected at %s: %v", ambTarget, statErr)
		}
		if _, statErr := os.Lstat(ambBackup); !os.IsNotExist(statErr) {
			t.Fatalf("removed ambiguous backup lingered at %s: %v", ambBackup, statErr)
		}
	})

	t.Run("unregistered_external_kind_defers_backup_deletion", func(t *testing.T) {
		root := t.TempDir()
		kindDir := filepath.Join(root, "unregistered-ext")
		backup := filepath.Join(kindDir, "ext1"+replaceBackupSuffix)
		target := filepath.Join(kindDir, "ext1")
		writeFakeRuntime(t, backup, Manifest{Commit: "ext1", Kind: "unregistered-ext"})
		writeFakeRuntime(t, target, Manifest{Commit: "ext1", Kind: "unregistered-ext"})

		err := RecoverReplacements(root)
		if !errors.Is(err, ErrAmbiguousReplacement) {
			t.Fatalf("expected ErrAmbiguousReplacement for unregistered external kind, got %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(backup, "manifest.json")); statErr != nil {
			t.Fatalf("unregistered external kind backup was deleted prematurely: %v", statErr)
		}
	})
}

func TestRecoverReplacementsIdentityAndStagingHardening(t *testing.T) {
	t.Run("remove_preserves_backup_with_different_layout_identity", func(t *testing.T) {
		cfg := &config.Config{DataRoot: t.TempDir(), ActiveRuntime: "active1"}
		root := cfg.RuntimesDir()
		writeCompleteFakeRuntime(t, filepath.Join(root, "active1"), Manifest{Commit: "active1"})

		// Case A: runtimes/abc declares commit "def", while abc.replace.tmp omits commit (identifies as "abc").
		targetA := filepath.Join(root, "abc")
		backupA := targetA + replaceBackupSuffix
		writeCompleteFakeRuntime(t, targetA, Manifest{Commit: "def"})
		writeCompleteFakeRuntime(t, backupA, Manifest{})

		if _, err := Remove(cfg, "def"); err != nil {
			t.Fatalf("Remove(def) failed: %v", err)
		}
		if _, err := os.Stat(filepath.Join(backupA, "manifest.json")); err != nil {
			t.Fatalf("backup belonging to commit abc was deleted while removing def: %v", err)
		}

		// Case B: runtimes/custom/v1 declares kind " " (identifies as reims-vgpu/v1), while v1.replace.tmp omits kind (identifies as custom/v1).
		targetB := filepath.Join(root, "custom", "v1")
		backupB := targetB + replaceBackupSuffix
		writeCompleteFakeRuntime(t, targetB, Manifest{Commit: "v1", Kind: " "})
		writeCompleteFakeRuntime(t, backupB, Manifest{Commit: "v1"})

		if _, err := Remove(cfg, DefaultKind+"/v1"); err != nil {
			t.Fatalf("Remove(reims-vgpu/v1) failed: %v", err)
		}
		if _, err := os.Stat(filepath.Join(backupB, "manifest.json")); err != nil {
			t.Fatalf("custom/v1 backup was deleted while removing reims-vgpu/v1: %v", err)
		}
	})

	t.Run("reinstall_refuses_to_overwrite_readable_target_of_another_kind", func(t *testing.T) {
		cfg := &config.Config{DataRoot: t.TempDir()}
		root := cfg.RuntimesDir()

		target := filepath.Join(root, StambhaKind, "arm1")
		backup := target + replaceBackupSuffix
		// Target has kind " " -> List identifies it as reims-vgpu/arm1.
		writeCompleteFakeRuntime(t, target, Manifest{Commit: "arm1", Kind: " "})
		writeFakeRuntime(t, backup, Manifest{Commit: "arm1", Kind: StambhaKind})

		good := filepath.Join(t.TempDir(), "stambha-arm1.tar.zst")
		writeTestTarZst(t, good, []tarEntry{
			{name: "manifest.json", body: `{"commit":"arm1","kind":"stambha-hosted","license":"GPL-2.0","source_package":"https://example.com/src.tar.gz"}`},
			{name: "bin/stambha-engine.exe", body: "eng"},
			{name: "qemu/bin/qemu-system-x86_64.exe", body: "qemu"},
			{name: "qemu/bin/qemu-img.exe", body: "img"},
			{name: "firmware/stambha.efi", body: "efi"},
			{name: "firmware/edk2-code.fd", body: "code"},
			{name: "firmware/edk2-vars.fd", body: "vars"},
		})
		if _, err := InstallFromArchive(cfg, good); err == nil || !strings.Contains(err.Error(), "refusing to replace runtime target") {
			t.Fatalf("expected refusal to replace different-kind target, got %v", err)
		}
		if _, err := os.Stat(filepath.Join(target, "manifest.json")); err != nil {
			t.Fatalf("different-kind target was deleted: %v", err)
		}
		if _, err := os.Stat(filepath.Join(backup, "manifest.json")); err != nil {
			t.Fatalf("backup was deleted despite target refusal: %v", err)
		}
	})

	t.Run("recovery_restores_nested_backup_with_whitespace_kind_as_default", func(t *testing.T) {
		root := t.TempDir()
		backup := filepath.Join(root, "custom", "ws1"+replaceBackupSuffix)
		writeCompleteFakeRuntime(t, backup, Manifest{Commit: "ws1", Kind: " "})

		if err := RecoverReplacements(root); err != nil {
			t.Fatalf("RecoverReplacements failed: %v", err)
		}
		if _, err := os.Stat(filepath.Join(root, "custom", "ws1", "manifest.json")); err != nil {
			t.Fatalf("nested backup with whitespace kind was left stranded: %v", err)
		}
		if _, err := os.Lstat(backup); !os.IsNotExist(err) {
			t.Fatalf("restored backup still exists: %v", err)
		}
	})

	t.Run("orphan_staging_cleanup_requires_reims_marker", func(t *testing.T) {
		root := t.TempDir()
		// Unrelated user directory matching the timestamp naming pattern must NEVER be deleted.
		userDir := filepath.Join(root, "notes.backup-20261211.tmp")
		if err := os.MkdirAll(userDir, 0o755); err != nil {
			t.Fatal(err)
		}
		userFile := filepath.Join(userDir, "important.txt")
		if err := os.WriteFile(userFile, []byte("keep-me"), 0o600); err != nil {
			t.Fatal(err)
		}

		// Genuine Reims-marked orphan staging directory and a lone leftover marker must be cleaned.
		staged := filepath.Join(root, "abc1234.remove-123456.tmp")
		if err := os.MkdirAll(staged, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(staged+runtimeStagingMarkerSuffix, []byte(runtimeStagingMarkerContent), 0o600); err != nil {
			t.Fatal(err)
		}
		loneMarker := filepath.Join(root, "def5678.backup-789012.tmp"+runtimeStagingMarkerSuffix)
		if err := os.WriteFile(loneMarker, []byte(runtimeStagingMarkerContent), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := RecoverReplacements(root); err != nil {
			t.Fatalf("RecoverReplacements failed: %v", err)
		}
		if got, err := os.ReadFile(userFile); err != nil || string(got) != "keep-me" {
			t.Fatalf("unmarked user directory was deleted or modified: %q, %v", got, err)
		}
		if _, err := os.Lstat(staged); !os.IsNotExist(err) {
			t.Fatalf("marked orphan staging dir was not cleaned: %v", err)
		}
		if _, err := os.Lstat(staged + runtimeStagingMarkerSuffix); !os.IsNotExist(err) {
			t.Fatalf("staging marker was not cleaned: %v", err)
		}
		if _, err := os.Lstat(loneMarker); !os.IsNotExist(err) {
			t.Fatalf("lone staging marker was not cleaned: %v", err)
		}

		// Recovery must also clean backup staging produced directly by stageRuntimeDir(backupDir, "backup").
		backupSrc := filepath.Join(root, "ghi9012"+replaceBackupSuffix)
		writeCompleteFakeRuntime(t, backupSrc, Manifest{Commit: "ghi9012"})
		stagedBackup, stagedMarker, err := stageRuntimeDir(backupSrc, "backup")
		if err != nil {
			t.Fatalf("stageRuntimeDir(backup) failed: %v", err)
		}
		if err := RecoverReplacements(root); err != nil {
			t.Fatalf("RecoverReplacements after stageRuntimeDir(backup) failed: %v", err)
		}
		if _, err := os.Lstat(stagedBackup); !os.IsNotExist(err) {
			t.Fatalf("staged backup dir %s was not cleaned by recovery: %v", stagedBackup, err)
		}
		if _, err := os.Lstat(stagedMarker); !os.IsNotExist(err) {
			t.Fatalf("staged backup marker %s was not cleaned by recovery: %v", stagedMarker, err)
		}
	})

	t.Run("reinstall_refuses_to_overwrite_target_with_symlinked_manifest", func(t *testing.T) {
		cfg := &config.Config{DataRoot: t.TempDir()}
		root := cfg.RuntimesDir()

		target := filepath.Join(root, StambhaKind, "arm2")
		metaDir := filepath.Join(target, "meta")
		if err := os.MkdirAll(metaDir, 0o755); err != nil {
			t.Fatal(err)
		}
		// Contained symlink pointing to a manifest that List identifies as DefaultKind.
		realManifest := filepath.Join(metaDir, "manifest.json")
		if err := os.WriteFile(realManifest, []byte(`{"commit":"arm2","kind":" "}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("meta", "manifest.json"), filepath.Join(target, "manifest.json")); err != nil {
			t.Skipf("symlink creation unavailable on this host: %v", err)
		}

		good := filepath.Join(t.TempDir(), "stambha-arm2.tar.zst")
		writeTestTarZst(t, good, []tarEntry{
			{name: "manifest.json", body: `{"commit":"arm2","kind":"stambha-hosted","license":"GPL-2.0","source_package":"https://example.com/src.tar.gz"}`},
			{name: "bin/stambha-engine.exe", body: "eng"},
			{name: "qemu/bin/qemu-system-x86_64.exe", body: "qemu"},
			{name: "qemu/bin/qemu-img.exe", body: "img"},
			{name: "firmware/stambha.efi", body: "efi"},
			{name: "firmware/edk2-code.fd", body: "code"},
			{name: "firmware/edk2-vars.fd", body: "vars"},
		})
		if _, err := InstallFromArchive(cfg, good); err == nil || !strings.Contains(err.Error(), "refusing to replace runtime target") {
			t.Fatalf("expected refusal to replace target with contained symlinked manifest of another kind, got %v", err)
		}
		if _, err := os.Stat(realManifest); err != nil {
			t.Fatalf("target with contained symlinked manifest was deleted: %v", err)
		}
	})

	t.Run("reinstall_refuses_contained_absolute_manifest_symlink", func(t *testing.T) {
		cfg := &config.Config{DataRoot: t.TempDir()}
		root := cfg.RuntimesDir()

		target := filepath.Join(root, "abs1")
		metaDir := filepath.Join(target, "meta")
		if err := os.MkdirAll(metaDir, 0o755); err != nil {
			t.Fatal(err)
		}
		realManifest := filepath.Join(metaDir, "manifest.json")
		if err := os.WriteFile(realManifest, []byte(`{"commit":"abs1"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realManifest, filepath.Join(target, "manifest.json")); err != nil {
			t.Skipf("symlink creation unavailable on this host: %v", err)
		}

		good := filepath.Join(t.TempDir(), "abs1.tar.zst")
		writeTestTarZst(t, good, []tarEntry{
			{name: "manifest.json", body: `{"commit":"abs1"}`},
			{name: "bin/reims-ctl.exe", body: "ctl"},
			{name: "qemu/bin/qemu-system-x86_64.exe", body: "qemu"},
		})
		if _, err := InstallFromArchive(cfg, good); err == nil || !strings.Contains(err.Error(), "non-relocatable manifest.json symlink") {
			t.Fatalf("expected non-relocatable manifest symlink refusal, got %v", err)
		}
		if _, err := os.Lstat(target + replaceBackupSuffix); !os.IsNotExist(err) {
			t.Fatalf("target should not have been moved to backup: %v", err)
		}
		if _, err := os.Stat(realManifest); err != nil {
			t.Fatalf("original target manifest was damaged: %v", err)
		}
	})

	t.Run("reinstall_refuses_relative_escaping_reentering_manifest_symlink", func(t *testing.T) {
		cfg := &config.Config{DataRoot: t.TempDir()}
		root := cfg.RuntimesDir()

		target := filepath.Join(root, "rel1")
		metaDir := filepath.Join(target, "meta")
		if err := os.MkdirAll(metaDir, 0o755); err != nil {
			t.Fatal(err)
		}
		realManifest := filepath.Join(metaDir, "manifest.json")
		if err := os.WriteFile(realManifest, []byte(`{"commit":"rel1"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		// Relative link that steps out of rel1 and re-enters it; moving rel1 to
		// rel1.replace.tmp would make this link dangle and strand recovery.
		if err := os.Symlink(filepath.Join("..", "rel1", "meta", "manifest.json"), filepath.Join(target, "manifest.json")); err != nil {
			t.Skipf("symlink creation unavailable on this host: %v", err)
		}

		good := filepath.Join(t.TempDir(), "rel1.tar.zst")
		writeTestTarZst(t, good, []tarEntry{
			{name: "manifest.json", body: `{"commit":"rel1"}`},
			{name: "bin/reims-ctl.exe", body: "ctl"},
			{name: "qemu/bin/qemu-system-x86_64.exe", body: "qemu"},
		})
		if _, err := InstallFromArchive(cfg, good); err == nil || !strings.Contains(err.Error(), "non-relocatable manifest.json symlink") {
			t.Fatalf("expected non-relocatable manifest symlink refusal for ../rel1/..., got %v", err)
		}
		if _, err := os.Lstat(target + replaceBackupSuffix); !os.IsNotExist(err) {
			t.Fatalf("target should not have been moved to backup: %v", err)
		}
	})
}
