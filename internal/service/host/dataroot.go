package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// DataRootChoice is a suggested data folder on one drive.
type DataRootChoice struct {
	Path        string  `json:"path"`
	FreeGB      float64 `json:"free_gb"`
	System      bool    `json:"system"`
	External    bool    `json:"external"` // USB disk: may be unplugged while a VM runs
	Recommended bool    `json:"recommended"`
}

// DataRootCheck describes a folder the user is about to choose.
type DataRootCheck struct {
	Path      string  `json:"path"`
	FreeGB    float64 `json:"free_gb"`
	System    bool    `json:"system"`
	External  bool    `json:"external"`
	HasConfig bool    `json:"has_config"` // an earlier reims-go data folder: its VMs are kept
	Error     string  `json:"error,omitempty"`
}

// SuggestDataRoots offers <drive>\Data\reims-go on each fixed drive, the
// non-system drive with the most free space first.
func SuggestDataRoots() []DataRootChoice {
	var out []DataRootChoice
	for _, d := range host.ListDrives() {
		out = append(out, DataRootChoice{
			Path:     filepath.Join(d.Root, "Data", "reims-go"),
			FreeGB:   d.FreeGB,
			System:   d.System,
			External: d.External,
		})
	}
	rank := func(c DataRootChoice) int {
		switch {
		case c.External:
			return 2
		case c.System:
			return 1
		}
		return 0
	}
	sort.SliceStable(out, func(i, j int) bool {
		if rank(out[i]) != rank(out[j]) {
			return rank(out[i]) < rank(out[j])
		}
		return out[i].FreeGB > out[j].FreeGB
	})
	if len(out) > 0 && !out[0].External {
		out[0].Recommended = true
	}
	return out
}

// CheckDataRoot reports free space and whether dir already holds reims-go data.
func CheckDataRoot(dir string, loc i18n.Locale) DataRootCheck {
	dir = strings.TrimSpace(dir)
	c := DataRootCheck{Path: dir}
	if err := ValidateDataRoot(dir, loc); err != nil {
		c.Error = err.Error()
		return c
	}
	c.FreeGB, _ = host.FreeGB(existingAncestor(dir))
	c.System = isSystemVolume(dir)
	vol := strings.ToUpper(filepath.VolumeName(dir))
	for _, d := range host.ListDrives() {
		if len(d.Root) >= 2 && strings.EqualFold(d.Root[:2], vol) {
			c.External = d.External
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "reims-go.json")); err == nil {
		c.HasConfig = true
	}
	return c
}

// ValidateDataRoot checks that dir is a usable absolute directory path for a
// reims-go data root.
func ValidateDataRoot(dir string, loc i18n.Locale) error {
	if dir == "" {
		return errors.New(i18n.T(loc, "setup.err.empty"))
	}
	if !filepath.IsAbs(dir) {
		return errors.New(i18n.T(loc, "setup.err.not_abs", dir))
	}
	if filepath.Clean(dir) == filepath.VolumeName(dir)+string(filepath.Separator) || filepath.Dir(dir) == dir {
		return errors.New(i18n.T(loc, "setup.err.whole_drive"))
	}
	if strings.ContainsAny(dir, ",") {
		return errors.New(i18n.T(loc, "setup.err.comma"))
	}
	if info, err := os.Stat(dir); err == nil && !info.IsDir() {
		return errors.New(i18n.T(loc, "setup.err.is_file", dir))
	}
	return nil
}

// CheckWritable verifies that a temporary file can be created and removed in dir.
func CheckWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".write-test-*")
	if err != nil {
		return fmt.Errorf("can't write to %s: %w", dir, err)
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

// LockDataRootSelections acquires runtime selection locks for source and target
// in deterministic order so concurrent switches in opposite directions cannot
// deadlock.
func LockDataRootSelections(ctx context.Context, source, target string) (func(), error) {
	if source == "" || dataroot.SamePath(source, target) {
		return rt.LockSelection(ctx, target)
	}
	norm := func(p string) string {
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		return strings.ToLower(filepath.Clean(p))
	}
	if norm(source) > norm(target) {
		source, target = target, source
	}
	first, err := rt.LockSelection(ctx, source)
	if err != nil {
		return nil, err
	}
	second, err := rt.LockSelection(ctx, target)
	if err != nil {
		first()
		return nil, err
	}
	return func() {
		second()
		first()
	}, nil
}

func existingAncestor(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(d); err == nil {
			return d
		}
		if filepath.Dir(d) == d {
			return d
		}
	}
}

func isSystemVolume(dir string) bool {
	sys := os.Getenv("SystemDrive")
	vol := filepath.VolumeName(dir)
	return sys != "" && vol != "" && strings.EqualFold(sys, vol)
}
