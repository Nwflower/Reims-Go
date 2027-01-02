package registry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

var validName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,63}$`)

// Store binds transactions to one lock domain. Dir must be the resolved
// registry directory returned by Dir(dataRoot), or an isolated directory.
type Store struct{ Dir string }

// ListRegistered returns a snapshot in registry order, even for detached drives.
func (s Store) ListRegistered() ([]Entry, error) {
	if strings.TrimSpace(s.Dir) == "" {
		return nil, errors.New("registry directory is required")
	}
	_, _, reg, err := loadRegistry(filepath.Join(s.Dir, "vms.toml"))
	return reg.VMs, err
}

func loadRegistry(path string) ([]byte, map[string]any, Registry, error) {
	doc := map[string]any{}
	var reg Registry
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, doc, reg, nil
	}
	if err != nil {
		return nil, nil, Registry{}, err
	}
	if err := toml.Unmarshal(raw, &doc); err != nil {
		return nil, nil, Registry{}, fmt.Errorf("parse %s: %w", path, err)
	}
	list, ok := doc["vm"].([]any)
	if !ok && doc["vm"] != nil {
		return nil, nil, Registry{}, fmt.Errorf("invalid VM entries in %s", path)
	}
	seen := map[string]bool{}
	for _, item := range list {
		fields, _ := item.(map[string]any)
		name, _ := fields["name"].(string)
		dir, _ := fields["dir"].(string)
		if name == "" || strings.TrimSpace(dir) == "" || seen[name] {
			return nil, nil, Registry{}, fmt.Errorf("invalid or duplicate VM registration in %s", path)
		}
		seen[name] = true
		reg.VMs = append(reg.VMs, Entry{Name: name, Dir: filepath.Clean(dir)})
	}
	return raw, doc, reg, nil
}

// UpdateRegistry reloads after locking and commits only if change succeeds.
// A name identifies a row across reordering and relocation. Renaming a VM is
// removal followed by addition, so it does not inherit another VM's metadata.
func (s Store) UpdateRegistry(ctx context.Context, change func(*Registry) error) error {
	return WithRegistryLock(ctx, s.Dir, func() error {
		path := filepath.Join(s.Dir, "vms.toml")
		raw, doc, reg, err := loadRegistry(path)
		if err != nil {
			return err
		}
		before := slices.Clone(reg.VMs)
		if err := change(&reg); err != nil {
			return err
		}
		if slices.Equal(before, reg.VMs) {
			return ctx.Err()
		}
		old, _ := doc["vm"].([]any)
		rows := make(map[string]map[string]any, len(old))
		for i, e := range before {
			rows[e.Name] = old[i].(map[string]any)
		}
		updated := make([]any, 0, len(reg.VMs))
		seen := map[string]bool{}
		for _, entry := range reg.VMs {
			if seen[entry.Name] || entry.Name == "" || strings.TrimSpace(entry.Dir) == "" {
				return fmt.Errorf("invalid or duplicate VM registration %q", entry.Name)
			}
			seen[entry.Name] = true
			row := rows[entry.Name]
			if row == nil {
				row = map[string]any{"name": entry.Name}
			}
			row["dir"] = filepath.Clean(entry.Dir)
			updated = append(updated, row)
		}
		doc["vm"] = updated
		return publish(ctx, path, raw, doc)
	})
}

// Append adds a row without reordering earlier imports. ctl's sorted add is
// provided by RegisterVM. Even an offline drive still reserves its VM name.
func (r *Registry) Append(name, vmDir string) error {
	if !validName.MatchString(name) || strings.TrimSpace(vmDir) == "" {
		return fmt.Errorf("invalid VM registration %q", name)
	}
	dir, err := filepath.Abs(vmDir)
	if err != nil {
		return err
	}
	for _, e := range r.VMs {
		if strings.EqualFold(e.Name, name) {
			return fmt.Errorf("a VM named %q is already registered", e.Name)
		}
		if e.Dir == dir || runtime.GOOS == "windows" && strings.EqualFold(e.Dir, dir) {
			return fmt.Errorf("%s is already registered as %q", dir, e.Name)
		}
	}
	r.VMs = append(r.VMs, Entry{Name: name, Dir: dir})
	return nil
}

// RegisterVM adds a VM and sorts by name, as ctl does.
func (s Store) RegisterVM(ctx context.Context, name, vmDir string) error {
	return s.UpdateRegistry(ctx, func(r *Registry) error {
		if err := r.Append(name, vmDir); err != nil {
			return err
		}
		slices.SortFunc(r.VMs, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })
		return nil
	})
}

// UnregisterVM removes only the named registration, leaving all VM files alone.
func (s Store) UnregisterVM(ctx context.Context, name string) error {
	return s.UpdateRegistry(ctx, func(r *Registry) error {
		for i, e := range r.VMs {
			if e.Name == name {
				r.VMs = slices.Delete(r.VMs, i, i+1)
				return nil
			}
		}
		return fmt.Errorf("VM %q: %w", name, os.ErrNotExist)
	})
}
