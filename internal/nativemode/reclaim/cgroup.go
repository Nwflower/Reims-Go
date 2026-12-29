package reclaim

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

var (
	// ErrUnsafeCgroupScope indicates a target cgroup scope is forbidden (e.g.
	// session.slice, PipeWire, BlueZ, D-Bus, logind, traversal, or overlaps the recovery chain).
	ErrUnsafeCgroupScope = errors.New("unsafe cgroup v2 freeze scope")
)

var forbiddenCgroupTokens = []string{
	"session.slice",
	"init.scope",
	"pipewire",
	"wireplumber",
	"pulseaudio",
	"bluez",
	"bluetooth",
	"dbus",
	"d-bus",
	"systemd-logind",
	"logind",
	"reims-native",
	"reims-vmm",
}

func normalizeCgroupPath(p string) (string, error) {
	raw := strings.TrimSpace(filepath.ToSlash(p))
	if raw == "" {
		return "", fmt.Errorf("%w: empty cgroup scope path", ErrUnsafeCgroupScope)
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." || seg == "." {
			return "", fmt.Errorf("%w: traversal segment %q in cgroup scope %q", ErrUnsafeCgroupScope, seg, p)
		}
	}
	if !strings.HasPrefix(raw, "/") {
		raw = "/" + raw
	}
	cleaned := path.Clean(raw)
	if cleaned == "/" || cleaned == "." || cleaned == "" {
		return "", fmt.Errorf("%w: root cgroup scope %q is forbidden", ErrUnsafeCgroupScope, p)
	}
	return cleaned, nil
}

func cgroupOverlaps(a, b string) bool {
	if a == "" || b == "" {
		return true
	}
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// VerifyCgroupIsolation validates candidate Linux cgroup v2 app scopes against
// the non-frozen supervision scopes (Agent, Watchdog, compositor, VMM) per
// native-mode-windows-v1.md §7. Rejects empty sets, path traversal (".."),
// app.slice as a whole, session.slice, PipeWire, BlueZ, D-Bus, logind, or any
// scope overlapping the supervision chain.
func VerifyCgroupIsolation(selfScopes, targetScopes []string) ([]string, error) {
	if len(selfScopes) == 0 {
		return nil, fmt.Errorf("%w: empty supervision scope set; cannot prove isolation", ErrUnsafeCgroupScope)
	}
	if len(targetScopes) == 0 {
		return nil, fmt.Errorf("%w: empty target scope set", ErrUnsafeCgroupScope)
	}
	normSelf := make([]string, 0, len(selfScopes))
	for _, s := range selfScopes {
		ns, err := normalizeCgroupPath(s)
		if err != nil {
			return nil, err
		}
		normSelf = append(normSelf, ns)
	}

	var safe []string
	for _, target := range targetScopes {
		nt, err := normalizeCgroupPath(target)
		if err != nil {
			return nil, err
		}
		if strings.HasSuffix(nt, "/app.slice") || nt == "/app.slice" {
			return nil, fmt.Errorf("%w: refusing whole-slice target %q", ErrUnsafeCgroupScope, target)
		}
		lower := strings.ToLower(nt)
		for _, tok := range forbiddenCgroupTokens {
			if strings.Contains(lower, tok) {
				return nil, fmt.Errorf("%w: forbidden service scope %q", ErrUnsafeCgroupScope, target)
			}
		}
		for _, self := range normSelf {
			if cgroupOverlaps(self, nt) {
				return nil, fmt.Errorf("%w: target %q overlaps supervision scope %q", ErrUnsafeCgroupScope, target, self)
			}
		}
		safe = append(safe, nt)
	}
	return safe, nil
}

// ResolveVerifiedCgroupDir verifies targetScope against selfScopes and binds it
// strictly to its real directory under cgroupRoot, rejecting symlinks or escapes.
func ResolveVerifiedCgroupDir(cgroupRoot string, selfScopes []string, targetScope string) (string, error) {
	safe, err := VerifyCgroupIsolation(selfScopes, []string{targetScope})
	if err != nil {
		return "", err
	}
	rootClean := filepath.Clean(strings.TrimSpace(cgroupRoot))
	if rootClean == "" || !filepath.IsAbs(rootClean) {
		return "", fmt.Errorf("%w: cgroup root must be an absolute path", ErrUnsafeCgroupScope)
	}
	realRoot, err := filepath.EvalSymlinks(rootClean)
	if err != nil {
		return "", fmt.Errorf("%w: resolve cgroup root %s: %v", ErrUnsafeCgroupScope, rootClean, err)
	}
	relScope := strings.TrimPrefix(safe[0], "/")
	joined := filepath.Join(realRoot, filepath.FromSlash(relScope))
	lst, err := os.Lstat(joined)
	if err != nil {
		return "", fmt.Errorf("%w: stat cgroup dir %s: %w", ErrUnsafeCgroupScope, joined, err)
	}
	if lst.Mode()&os.ModeSymlink != 0 || !lst.IsDir() {
		return "", fmt.Errorf("%w: cgroup target %s must be a real non-symlink directory", ErrUnsafeCgroupScope, joined)
	}
	realTarget, err := filepath.EvalSymlinks(joined)
	if err != nil {
		return "", fmt.Errorf("%w: resolve cgroup dir %s: %w", ErrUnsafeCgroupScope, joined, err)
	}
	// Reject any symlink indirection along ancestor segments too (e.g. a symlink
	// inside cgroupRoot pointing to a supervision scope or session.slice).
	if filepath.Clean(realTarget) != filepath.Clean(joined) {
		return "", fmt.Errorf("%w: cgroup dir %s resolved via symlink to %s", ErrUnsafeCgroupScope, joined, realTarget)
	}
	rel, err := filepath.Rel(realRoot, realTarget)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: resolved dir %s escapes cgroup root %s", ErrUnsafeCgroupScope, realTarget, realRoot)
	}
	resolvedScope := "/" + filepath.ToSlash(rel)
	if _, err := VerifyCgroupIsolation(selfScopes, []string{resolvedScope}); err != nil {
		return "", fmt.Errorf("%w: resolved scope %q failed isolation check: %v", ErrUnsafeCgroupScope, resolvedScope, err)
	}
	return realTarget, nil
}

// FreezeCgroupDir records the scope's prior freeze state, writes "1" to
// cgroup.freeze, and waits up to timeout for cgroup.events to report "frozen 1".
func FreezeCgroupDir(cgroupDir string, timeout time.Duration) (wasFrozen bool, err error) {
	freezePath := filepath.Join(cgroupDir, "cgroup.freeze")
	eventsPath := filepath.Join(cgroupDir, "cgroup.events")
	raw, err := os.ReadFile(freezePath)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", freezePath, err)
	}
	wasFrozen = strings.TrimSpace(string(raw)) == "1"
	if wasFrozen {
		return true, nil
	}
	if err := os.WriteFile(freezePath, []byte("1\n"), 0o644); err != nil {
		return false, fmt.Errorf("freeze %s: %w", freezePath, err)
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		ev, err := os.ReadFile(eventsPath)
		if frozen, parseErr := ParseCgroupFrozen(string(ev)); err == nil && parseErr == nil && frozen {
			return false, nil
		}
		if time.Now().After(deadline) {
			_ = os.WriteFile(freezePath, []byte("0\n"), 0o644)
			return false, fmt.Errorf("timed out waiting for frozen 1 in %s", eventsPath)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

// ThawCgroupDir restores a previously unfrozen cgroup v2 scope back to "0".
func ThawCgroupDir(cgroupDir string, wasFrozen bool) error {
	if wasFrozen {
		return nil
	}
	freezePath := filepath.Join(cgroupDir, "cgroup.freeze")
	if err := os.WriteFile(freezePath, []byte("0\n"), 0o644); err != nil {
		return fmt.Errorf("thaw %s: %w", freezePath, err)
	}
	return nil
}

// ParseCgroupFrozen requires exactly one well-formed frozen value. Missing
// data must never be interpreted as evidence that the recovery chain is live.
func ParseCgroupFrozen(events string) (bool, error) {
	found, frozen := false, false
	for _, line := range strings.Split(events, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "frozen" {
			continue
		}
		if found || len(fields) != 2 || (fields[1] != "0" && fields[1] != "1") {
			return false, errors.New("invalid frozen field in cgroup.events")
		}
		found, frozen = true, fields[1] == "1"
	}
	if !found {
		return false, errors.New("missing frozen field in cgroup.events")
	}
	return frozen, nil
}
