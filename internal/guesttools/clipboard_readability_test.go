package guesttools

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestGuestAgentChecksHostedClipboardReadabilityBeforePublishing(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is unavailable")
	}
	fixture, err := filepath.Abs("testdata/pasteboard.cjs")
	if err != nil {
		t.Fatal(err)
	}
	const dropID = "clip-0123456789abcdef"
	const previous = `{"changeCount":7,"items":[{"public.utf8-plain-text":"guest copy"}]}`
	paths := []string{"mount/" + dropID + "/empty.txt", "mount/" + dropID + "/empty-dir", "mount/" + dropID + "/folder"}
	for _, tc := range []struct {
		name   string
		denied string
		mode   string
		want   string
		probe  bool
	}{
		{name: "files and folders readable", want: "ok", probe: true},
		{name: "file stat passes but cannot read", denied: paths[0], want: "unreadable", probe: true},
		{name: "directory stat passes but cannot list", denied: paths[1], want: "unreadable", probe: true},
		{name: "missing selection", want: "remount"},
		{name: "local archive cache skips the network probe", denied: paths[0], mode: "cache", want: "ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, contents string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, path := range paths[1:] {
				if err := os.MkdirAll(filepath.Join(dir, path), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.want != "remount" {
				write(paths[0], "")
			}
			write(paths[2]+"/first.txt", "first")
			write("manifest.json", `{"drop_id":"`+dropID+`","items":["empty.txt","empty-dir","folder"]}`)
			write("drop-resolve.js", guestDropResolveJS)
			write("test-pasteboard.json", previous)
			if tc.denied != "" {
				data, err := json.Marshal([]string{tc.denied})
				if err != nil {
					t.Fatal(err)
				}
				write("test-hosted-probe-denied.json", string(data))
			}
			cmd := exec.CommandContext(t.Context(), node, fixture, "drop-resolve.js", "write-clip-files",
				"manifest.json", "mount", "7", tc.mode)
			cmd.Dir = dir
			output, err := cmd.CombinedOutput()
			if got := strings.TrimSpace(string(output)); err != nil || got != tc.want {
				t.Fatalf("write clipboard = %q, want %q, err=%v", got, tc.want, err)
			}
			probed, err := os.ReadFile(filepath.Join(dir, "test-hosted-probe.json"))
			if tc.probe {
				var got []string
				if err != nil || json.Unmarshal(probed, &got) != nil || !slices.Equal(got, paths) {
					t.Fatalf("probe paths = %q, want %v, err=%v", probed, paths, err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected probe for %s, err=%v", tc.want, err)
			}
			if tc.want != "ok" {
				got, err := os.ReadFile(filepath.Join(dir, "test-pasteboard.json"))
				if err != nil || string(got) != previous {
					t.Fatalf("guest clipboard changed after failed readiness check: %q, err=%v", got, err)
				}
			}
		})
	}
}
