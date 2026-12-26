//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRequireWebKitHelpersAcceptsInstalledHelper(t *testing.T) {
	dir := t.TempDir()
	helper := filepath.Join(dir, "WebKitNetworkProcess")
	if err := os.WriteFile(helper, []byte("helper"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := requireWebKitHelperPaths([]string{filepath.Join(dir, "missing"), helper}); err != nil {
		t.Fatal(err)
	}
}

func TestRequireWebKitHelpersReportsMissingPackage(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "WebKitNetworkProcess")
	err := requireWebKitHelperPaths([]string{missing})
	if err == nil || !strings.Contains(err.Error(), "webkit2gtk-4.1") || !strings.Contains(err.Error(), missing) {
		t.Fatalf("requireWebKitHelperPaths = %v, want missing webkit2gtk-4.1 and searched paths", err)
	}
}

func TestWebKitHelperCandidatesIncludeDistroLayouts(t *testing.T) {
	got := strings.Join(webkitHelperCandidates(), "\n")
	for _, want := range []string{
		"/usr/lib/webkit2gtk-4.1/WebKitNetworkProcess",
		"/usr/lib64/webkit2gtk-4.1/WebKitNetworkProcess",
		"/usr/libexec/webkit2gtk-4.1/WebKitNetworkProcess",
		"/usr/lib/x86_64-linux-gnu/webkit2gtk-4.1/WebKitNetworkProcess",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("candidates missing %s in %s", want, got)
		}
	}
}
