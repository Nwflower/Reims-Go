package linuxhost

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/reclaim"
)

// RecoveryPIDs must already be placed in non-frozen scopes by the launcher.
// Read their actual unified cgroups, never trust planned scope names.
type RecoveryPIDs struct {
	Supervisor, Watchdog, Compositor, VMM int
}

func unifiedScope(pid int) (string, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", pid))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if p, ok := strings.CutPrefix(line, "0::"); ok {
			return p, nil
		}
	}
	return "", reclaim.ErrUnsafeCgroupScope
}

func (s *Session) root() string {
	if s.CgroupRoot != "" {
		return s.CgroupRoot
	}
	return "/sys/fs/cgroup"
}

func checkScope(scope string) error {
	if !path.IsAbs(scope) || scope != path.Clean(scope) || !strings.HasSuffix(scope, ".scope") || strings.ContainsAny(scope, "\\:\x00\n\r") {
		return fmt.Errorf("%w: invalid scope %q", reclaim.ErrUnsafeCgroupScope, scope)
	}
	return nil
}

func (s *Session) protectedScopes(pids RecoveryPIDs) ([]string, error) {
	read := s.readScope
	if read == nil {
		read = unifiedScope
	}
	var scopes []string
	seen := map[int]bool{}
	for _, pid := range []int{pids.Supervisor, pids.Watchdog, pids.Compositor, pids.VMM} {
		if pid <= 0 || seen[pid] {
			return nil, fmt.Errorf("%w: missing or duplicate recovery PID", reclaim.ErrUnsafeCgroupScope)
		}
		seen[pid] = true
		p, err := read(pid)
		if err != nil {
			return nil, fmt.Errorf("%w: PID %d: %w", reclaim.ErrUnsafeCgroupScope, pid, err)
		}
		if err = checkScope(p); err != nil {
			return nil, err
		}
		dir := os.DirFS(filepath.Join(s.root(), filepath.FromSlash(p)))
		frozen, err := freezeSetting(dir)
		if err != nil || frozen {
			return nil, fmt.Errorf("%w: recovery scope %q not confirmed thawed (%v)", reclaim.ErrUnsafeCgroupScope, p, err)
		}
		effective, err := frozenEvent(dir)
		if err != nil || effective {
			return nil, fmt.Errorf("%w: recovery scope %q not running (%v)", reclaim.ErrUnsafeCgroupScope, p, err)
		}
		scopes = append(scopes, p)
	}
	return scopes, nil
}

func (s *Session) appDir(protected []string, p string) (string, error) {
	if err := checkScope(p); err != nil {
		return "", err
	}
	if path.Base(path.Dir(p)) != "app.slice" || len(protected) != 4 {
		return "", fmt.Errorf("%w: require a single application scope and four protected roles", reclaim.ErrUnsafeCgroupScope)
	}
	return reclaim.ResolveVerifiedCgroupDir(s.root(), protected, p)
}

func freezeSetting(dir fs.FS) (bool, error) {
	raw, err := fs.ReadFile(dir, "cgroup.freeze")
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(string(raw)) {
	case "1":
		return true, nil
	case "0":
		return false, nil
	default:
		return false, errors.New("invalid cgroup.freeze value")
	}
}

func frozenEvent(dir fs.FS) (bool, error) {
	raw, err := fs.ReadFile(dir, "cgroup.events")
	if err != nil {
		return false, err
	}
	return reclaim.ParseCgroupFrozen(string(raw))
}

// Never create missing controller files (notably memory.reclaim).
func (s *Session) writeControl(dir *os.Root, name, value string) error {
	if s.write != nil {
		return s.write(dir, name, value)
	}
	st, err := dir.Lstat(name)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%w: %s is not a controller file", reclaim.ErrUnsafeCgroupScope, name)
	}
	f, err := dir.OpenFile(name, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(value + "\n")
	return errors.Join(err, f.Close())
}

func (s *Session) setFrozen(ctx context.Context, dir *os.Root, want bool) error {
	value := "0"
	if want {
		value = "1"
	}
	if err := s.writeControl(dir, "cgroup.freeze", value); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout())
	defer cancel()
	for {
		frozen, err := frozenEvent(dir.FS())
		if err != nil {
			return err
		}
		if frozen == want {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for frozen %s in %s: %w", value, dir.Name(), ctx.Err())
		case <-time.After(15 * time.Millisecond):
		}
	}
}

// Freeze validates the complete batch before touching any application. An
// interrupted batch rolls back in reverse order using the durable prefix.
func (s *Session) Freeze(ctx context.Context, pids RecoveryPIDs, targets []string, reclaimBytes uint64) (err error) {
	rec, err := s.recovery()
	if err != nil {
		return err
	}
	if len(rec.Scopes) > 0 {
		return errors.New("outstanding cgroup recovery")
	}
	protected, err := s.protectedScopes(pids)
	if err != nil {
		return err
	}
	if _, err = reclaim.VerifyCgroupIsolation(protected, targets); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, p := range targets {
		if seen[p] {
			return fmt.Errorf("%w: duplicate scope %q", reclaim.ErrUnsafeCgroupScope, p)
		}
		seen[p] = true
		if _, err = s.appDir(protected, p); err != nil {
			return err
		}
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.Thaw(context.WithoutCancel(ctx)))
		}
	}()
	for _, p := range targets {
		if err = ctx.Err(); err != nil {
			return err
		}
		current, err := s.protectedScopes(pids)
		if err != nil {
			return err
		}
		if !slices.Equal(current, protected) {
			return fmt.Errorf("%w: supervision chain moved", reclaim.ErrUnsafeCgroupScope)
		}
		rec.Protected = protected
		if err := s.freezeScope(ctx, rec, p, reclaimBytes); err != nil {
			return err
		}
	}
	return nil
}

// Keep the directory handle pinned across stat, WAL persistence and writes.
// Reopening a path after the identity check could thaw a replacement scope.
func (s *Session) openScope(protected []string, p string) (*os.Root, journal.FrozenScope, error) {
	entry := journal.FrozenScope{Path: p}
	path, err := s.appDir(protected, p)
	if err != nil {
		return nil, entry, err
	}
	dir, err := os.OpenRoot(path)
	if err != nil {
		return nil, entry, err
	}
	stat := s.scopeID
	if stat == nil {
		stat = scopeIdentity
	}
	entry.Dev, entry.Inode, err = stat(dir)
	if err != nil {
		_ = dir.Close()
		return nil, entry, err
	}
	return dir, entry, nil
}

func (s *Session) freezeScope(ctx context.Context, rec *journal.LinuxRecovery, p string, reclaimBytes uint64) error {
	dir, entry, err := s.openScope(rec.Protected, p)
	if err != nil {
		return err
	}
	defer dir.Close()
	entry.WasFrozen, err = freezeSetting(dir.FS())
	if err != nil {
		return err
	}
	rec.Scopes = append(rec.Scopes, entry)
	if err = s.Store.Save(s.Journal); err != nil {
		rec.Scopes = rec.Scopes[:len(rec.Scopes)-1]
		return err
	}
	if entry.WasFrozen {
		if frozen, err := frozenEvent(dir.FS()); err != nil || !frozen {
			return fmt.Errorf("unconfirmed pre-existing freeze on %s: %v", p, err)
		}
		return nil
	}
	if err = s.setFrozen(ctx, dir, true); err != nil {
		return err
	}
	if reclaimBytes > 0 {
		// The optional memory controller may reject partial reclaim.
		_ = s.writeControl(dir, "memory.reclaim", strconv.FormatUint(reclaimBytes, 10))
	}
	return nil
}

func (s *Session) thawScope(ctx context.Context, protected []string, entry journal.FrozenScope) error {
	dir, current, err := s.openScope(protected, entry.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil // only a missing scope, never a missing controller file
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	if entry.Inode == 0 {
		return errors.New("missing frozen scope identity")
	}
	if current.Dev != entry.Dev || current.Inode != entry.Inode {
		return nil // same path, different instance
	}
	return s.setFrozen(ctx, dir, false)
}

// Thaw revalidates every WAL path. Already frozen scopes remain untouched.
// A broken scope must not strand the other apps. Leave only failed entries
// in the journal for the next recovery owner, retaining their original order.
func (s *Session) Thaw(ctx context.Context) error {
	rec, err := s.recovery()
	if err != nil {
		return err
	}
	var failures []error
	for i := len(rec.Scopes) - 1; i >= 0; i-- {
		if err = ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		entry := rec.Scopes[i]
		if !entry.WasFrozen {
			if err := s.thawScope(ctx, rec.Protected, entry); err != nil {
				failures = append(failures, fmt.Errorf("thaw %s: %w", entry.Path, err))
				continue
			}
		}
		rec.Scopes = slices.Delete(rec.Scopes, i, i+1)
		if err = s.Store.Save(s.Journal); err != nil {
			rec.Scopes = slices.Insert(rec.Scopes, i, entry)
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
