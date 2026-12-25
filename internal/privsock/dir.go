// Package privsock prepares owner-only directories for local Unix sockets.
package privsock

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"
)

const (
	// Keep below Darwin's 104-byte sockaddr_un.sun_path limit (103 + NUL),
	// which is also safely below Linux's 108-byte limit.
	maxControlSocketPathLen = 103
	maxVMSocketPathLen      = 100
)

// Prepare ensures the parent directory of socketPath is a private directory
// owned by the current user. Missing directories are created with mode 0700.
func Prepare(socketPath string) error {
	return prepareDir(filepath.Dir(socketPath))
}

// Suitable reports whether dir can safely host a private Unix socket.
func Suitable(dir string) bool {
	return suitableDir(dir)
}

// ChooseSocketPath returns the first candidate whose parent directory is
// suitable. If none are suitable, it returns the last non-empty candidate.
func ChooseSocketPath(candidates []string) string {
	var last string
	for _, cand := range candidates {
		if cand == "" {
			continue
		}
		last = cand
		if Suitable(filepath.Dir(cand)) {
			return cand
		}
	}
	return last
}

// ControlSocketCandidates returns all candidate Unix socket paths for the
// local desktop control endpoint within the sun_path length limit, ordered by
// preference.
func ControlSocketCandidates(exeHash, userScope string) []string {
	name := "control-" + exeHash + "-" + userScope + ".sock"
	var candidates []string
	for _, dir := range controlSocketDirs(userScope) {
		cand := filepath.Join(dir, name)
		if len(cand) <= maxControlSocketPathLen {
			candidates = append(candidates, cand)
		}
	}
	if len(candidates) == 0 {
		for _, dir := range controlSocketDirs(userScope) {
			return []string{filepath.Join(dir, name)}
		}
		return []string{name}
	}
	return candidates
}

// ControlSocketPath selects a deterministic owner-private Unix socket path for
// the local desktop control endpoint within the sun_path length limit.
func ControlSocketPath(exeHash, userScope string) string {
	candidates := ControlSocketCandidates(exeHash, userScope)
	if chosen := ChooseSocketPath(candidates); chosen != "" {
		return chosen
	}
	return candidates[0]
}

// VMSocketPath selects a private AF_UNIX socket path for a VM bridge or
// Guest Tools management channel within the sun_path length limit.
func VMSocketPath(vmDir, tmpDir, vmName, fileName string) string {
	var candidates []string
	add := func(dir, name string) {
		if dir == "" || name == "" {
			return
		}
		cand := filepath.Join(dir, name)
		if len(cand) <= maxVMSocketPathLen {
			candidates = append(candidates, cand)
		}
	}
	add(vmDir, fileName)
	sum := sha256.Sum256([]byte(strings.ToLower(vmName) + ":" + strings.ToLower(filepath.Clean(vmDir)) + ":" + fileName))
	short := hex.EncodeToString(sum[:6])
	name := "rg-" + short + ".sock"
	add(tmpDir, name)
	for _, dir := range vmSocketFallbackDirs() {
		add(dir, name)
	}
	if len(candidates) == 0 {
		if tmpDir != "" {
			candidates = append(candidates, filepath.Join(tmpDir, name))
		} else {
			candidates = append(candidates, filepath.Join(vmDir, name))
		}
	}
	return ChooseSocketPath(candidates)
}
