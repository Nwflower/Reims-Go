package guesttools

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestGuestAgentClipboardScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if runtime.GOOS == "windows" {
		const gitSH = "C:/Program Files/Git/bin/sh.exe"
		if _, statErr := os.Stat(gitSH); statErr == nil {
			sh, err = gitSH, nil
		}
	}
	if err != nil {
		t.Skip("POSIX sh is unavailable")
	}
	agent := string(GuestAgentScript())
	cases, err := os.ReadFile("testdata/clipboard_agent_fixture.sh")
	if err != nil {
		t.Fatal(err)
	}
	clipboardShellFixture := clipboardShellFixtureHarness + strings.ReplaceAll(string(cases), "\r\n", "\n")
	start := strings.Index(agent, "read_local_clipboard() {")
	end := strings.Index(agent, "sync_files() {")
	if start < 0 || end <= start {
		t.Fatal("missing generated clipboard code")
	}
	if !regexp.MustCompile(`agent_version\\":([6-9]|[1-9][0-9]+)[,\}]`).MatchString(agent) {
		t.Fatal("clipboard sync requires agent version 6 or newer")
	}
	if !strings.Contains(agent[start:end], `-H "Content-Type: $ct" ${1+"$@"}`) {
		t.Fatal("POST must guard empty positional arguments under Bash 3.2 set -u")
	}
	textInput := scriptSection(t, agent, "inject_text() {", "\ntext_input_loop &")
	dropProbe := scriptSection(t, guestDropAgent, "\ndrop_helper() {", "\nplace_drop_unique() (")
	hashing := scriptSection(t, agent, "hash_file() {", "update_desktop_link() {")
	_, mainLoop, _ := strings.Cut(agent, "\ntext_input_loop &")

	t.Run("hashing", func(t *testing.T) {
		t.Parallel()
		lockShellFixture(t)
		tmp := t.TempDir()
		data := []byte("first line\nsecond line\x00\xff")
		if err := os.WriteFile(filepath.Join(tmp, "payload"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		script := filepath.Join(tmp, "hash-test.sh")
		code := "set -eu\nPATH=\"/usr/bin:/bin:$PATH\"\n" + hashing
		if runtime.GOOS == "windows" {
			// Git Bash ships sha256sum in place of macOS shasum.
			code += "shasum() { [ \"$1/$2\" = -a/256 ] || return 1; shift 2; sha256sum ${1+\"$@\"}; }\n"
		}
		code += "hash_file payload\nhash_png_file payload\nhash_files_file payload\n"
		if err := os.WriteFile(script, []byte(code), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, sh, script)
		cmd.Dir = tmp
		out, err := cmd.CombinedOutput()
		want := fmt.Sprintf("%x\n%x\n%x\n", sha256.Sum256(data),
			sha256.Sum256(append([]byte("png:"), data...)), sha256.Sum256(append([]byte("files:"), data...)))
		if err != nil || string(out) != want {
			t.Fatalf("clipboard hashes: got %q, want %q, error %v", out, want, err)
		}
	})

	for _, group := range []struct {
		name  string
		cases []string
	}{
		{"download", []string{"failed_png", "failed_text", "missing_hash", "reencoded_png"}},
		{"paste_ready", []string{
			"paste_ack_text", "paste_ack_preapplied", "paste_ack_local_change", "paste_ack_unmarked",
			"paste_ack_png", "paste_ack_unstable_png", "paste_ack_without_request",
			"paste_recheck_guest_owned", "paste_recheck_local_change", "paste_recheck_inject", "paste_recheck_drop",
			"paste_recheck_file_receipt",
		}},
		{"download_during_copy", []string{
			"guest_changes_during_get", "cold_guest_changes_during_get", "cold_lock_during_get", "repeat_host_copy",
		}},
		{"upload_conflicts", []string{"conflict", "conflict_skipped_host"}},
		{"upload_errors", []string{"oversized", "disabled_upload", "post_error"}},
		{"direction_switch", []string{"guest_only_after_switch", "repeat_after_direction_switch"}},
		{"initial_sync", []string{"cold_guest_only", "cold_304"}},
		{"local_formats", []string{
			"empty_text_and_png_fallback", "unreadable_clipboard", "non_text_clipboard", "empty_text_clipboard",
		}},
		{"locking", []string{"stale_lock", "lock_during_get", "drop_during_get", "live_lock", "dead_lock"}},
		{"static_count", []string{"static_tiff", "static_png", "host_image_while_static"}},
		{"changing_count", []string{"new_local_png", "change_during_read", "change_during_get"}},
		{"count_after_write", []string{"change_after_write", "injection_restores_png"}},
		{"upload_retries", []string{"retry_conflict", "retry_server_error", "retry_transport_error"}},
		{"settled_uploads", []string{"settled_conflict", "settled_oversized", "settled_disabled"}},
		{"unavailable_count", []string{"count_unavailable", "count_invalid", "count_failed"}},
		{"read_recovery", []string{"info_failed_with_count", "failed_pbpaste", "read_failure_text"}},
		{"image_read_recovery", []string{"read_failure_png", "read_failure_tiff_export", "read_failure_tiff_sips"}},
		{"failed_download_recheck", []string{
			"recheck_failure_png", "recheck_failure_tiff_export", "recheck_failure_tiff_sips",
		}},
		{"counter", []string{
			"offline", "stable", "empty", "reconnect", "host", "changed", "retry", "helper_bad",
			"helper_missing", "helper_stuck", "helper_gone", "disabled", "inject", "foreground", "fallback",
			"helper_partial", "helper_colon", "helper_ignores_term", "stale", "interrupted", "delayed", "lost_count",
			"missing_config", "missing_auth", "pause", "pause_leftover", "auth_gap", "auth_leftover",
		}},
		{"worker", []string{"clipboard_worker", "clipboard_disabled", "clipboard_reenabled"}},
		{"input_restore", []string{
			"input_restores_text", "input_restores_png", "input_restores_empty", "input_restores_tiff",
		}},
		{"input_errors_and_conflicts", []string{
			"input_failed", "input_preserves_new_copy", "input_exits_with_lock",
		}},
		{"file_delivery", []string{"host_files_sync_no_echo", "host_files_reordered_readback", "host_files_failed_write", "host_files_partial_write", "guest_files_do_not_overwrite_host", "foreign_drop_mount", "host_files_tar_fallback", "host_files_tar_fallback_changed"}},
		{"file_readiness", []string{
			"host_files_receipt", "host_files_both_receipts", "host_files_unreadable_fallback", "host_files_unreadable_fallback_conflict",
			"host_files_unreadable_without_fallback", "host_files_no_ack_failed_write",
		}},
		{"file_permissions", []string{
			"host_files_permission_allow", "host_files_permission_deny", "host_files_permission_cached_deny",
			"host_files_permission_changed_during_probe",
		}},
		{"file_upload", []string{"guest_files_tar_upload", "guest_files_legacy_no_upload", "guest_files_tar_hosted_no_upload", "guest_files_tar_upload_changed", "guest_files_tar_upload_retry"}},
		{"file_retry", []string{
			"host_files_remount_and_fail_no_spin", "host_files_new_event_during_retry",
			"host_ignores_conditional_file_retry", "host_files_retry_preserves_new_copy",
		}},
		{"probe_errors", []string{
			"probe_failure_after_files", "probe_failure_during_get", "probe_failure_after_write",
			"probe_recovers_during_get", "failed_pbpaste_formats", "failed_file_probe",
		}},
		{"probe_recovery", []string{"failed_png_readback", "new_guest_png_after_failed_readback", "legacy_host_png"}},
		{"injection_timing", []string{"injection_during_read", "injection_during_get", "injection_finishes_during_read", "injection_finishes_during_get"}},
	} {
		t.Run(group.name, func(t *testing.T) {
			t.Parallel()
			lockShellFixture(t)
			tmp := t.TempDir()
			script := filepath.Join(tmp, "clipboard-test.sh")
			fixtureCode := clipboardShellFixture
			if group.name == "counter" {
				counter, err := os.ReadFile("testdata/clipboard_counter_fixture.sh")
				if err != nil {
					t.Fatal(err)
				}
				fixtureCode = clipboardShellFixtureHarness + strings.ReplaceAll(string(counter), "\r\n", "\n")
			}
			code := "set -eu\nPATH=\"/usr/bin:/bin:$PATH\"\nnow=$(date +%s)\nrun_case() (\ncd \"$1\"\n" +
				normalizeLF(rawGuestCurlHelpers) + agent[start:end] + textInput + dropProbe + fixtureCode
			if group.name == "worker" {
				code += "\nif [ \"$1\" = clipboard_worker ]; then\ntext_input_loop &" + mainLoop + "\nfi\n"
			}
			code += "\n)\nfor scenario do\n    printf '%s\\n' \"$scenario\"\n    run_case \"$scenario\"\ndone\n"
			for _, name := range group.cases {
				if err := os.Mkdir(filepath.Join(tmp, name), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			var cmdEnv []string
			if group.name == "file_delivery" || group.name == "file_readiness" || group.name == "file_permissions" {
				fixture, err := filepath.Abs("testdata/pasteboard.cjs")
				if err != nil {
					t.Fatal(err)
				}
				for _, name := range group.cases {
					if err := os.WriteFile(filepath.Join(tmp, name, "drop-resolve.js"), []byte(guestDropResolveJS), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				cmdEnv = append(os.Environ(), "PASTEBOARD_FIXTURE="+filepath.ToSlash(fixture))
			}
			if err := os.WriteFile(script, []byte(code), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, sh, append([]string{script}, group.cases...)...)
			cmd.Dir = tmp
			cmd.Env = cmdEnv
			if out, err := cmd.CombinedOutput(); err != nil {
				if ctx.Err() != nil {
					t.Fatalf("clipboard script: %v\n%s", ctx.Err(), out)
				}
				t.Fatalf("clipboard script: %v\n%s", err, out)
			}
		})
	}
}

func TestGuestAgentClipboardCounterBridge(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is unavailable")
	}
	cmd := exec.CommandContext(t.Context(), node, "testdata/clipboard_counter.cjs", "scripts/guest_agent_clipboard.sh")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("clipboard counter bridge: %v\n%s", err, out)
	}
}

func TestGuestAgentLocalFileClipboardPaths(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is unavailable")
	}
	fixture, err := filepath.Abs("testdata/pasteboard.cjs")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	urls := strings.Join([]string{
		"file:///Users/guest/Desktop/local%20file.txt",
		"file:///Users/guest/Desktop/local%20file.txt",
		"file:///private/guest/dropmount/shared",
		"file:///Volumes/DropAlias/shared",
		"file:///.file/example",
		"file:///private/guest/cache/clip-batch/fallback",
		"file:///private/guest/",
		"file:///private/guest/DropMount-neighbor/local/",
		"file://server/volume/network",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, "urls"), []byte(urls), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "resolver.js"), []byte(guestDropResolveJS), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, fixture, "resolver.js", "local-clip-paths", "urls",
		"/private/guest/DropMount", "/private/guest/cache")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if want := "/Users/guest/Desktop/local file.txt\n/private/guest/DropMount-neighbor/local\n"; err != nil || string(out) != want {
		t.Fatalf("guest file clipboard paths: got %q, want %q, error %v", out, want, err)
	}
}
