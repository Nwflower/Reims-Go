//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func webkitHelperCandidates() []string {
	seen := map[string]bool{}
	var out []string
	add := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		out = append(out, path)
	}
	addPkgConfigDir := func(variable string) {
		raw, err := exec.Command("pkg-config", "--variable="+variable, "webkit2gtk-4.1").Output()
		if err != nil {
			return
		}
		dir := strings.TrimSpace(string(raw))
		if dir == "" {
			return
		}
		add(filepath.Join(dir, "webkit2gtk-4.1", "WebKitNetworkProcess"))
		add(filepath.Join(dir, "WebKitNetworkProcess"))
	}
	addPkgConfigDir("libexecdir")
	addPkgConfigDir("libdir")
	for _, dir := range []string{
		"/usr/lib/webkit2gtk-4.1",
		"/usr/lib64/webkit2gtk-4.1",
		"/usr/libexec/webkit2gtk-4.1",
		"/usr/lib/x86_64-linux-gnu/webkit2gtk-4.1",
	} {
		add(filepath.Join(dir, "WebKitNetworkProcess"))
	}
	if matches, err := filepath.Glob("/usr/lib*/webkit2gtk-4.1"); err == nil {
		for _, dir := range matches {
			add(filepath.Join(dir, "WebKitNetworkProcess"))
		}
	}
	return out
}

func requireWebKitHelpers() error {
	return requireWebKitHelperPaths(webkitHelperCandidates())
}

func requireWebKitHelperPaths(paths []string) error {
	for _, path := range paths {
		if st, err := os.Stat(path); err == nil && !st.IsDir() {
			return nil
		}
	}
	return fmt.Errorf("WebKitGTK 4.1 helpers are missing; searched %s; install webkit2gtk-4.1 and start the client again", strings.Join(paths, ", "))
}
