package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/service/guestlink"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// LockCreateTarget keeps the shared GUI/CLI lock outside the VM inventory, even before the first create.
func LockCreateTarget(target string, busy error) (*os.File, error) {
	if target == "" {
		return nil, errors.New("VM creation directory is required")
	}
	path := target + ".reims-go-create.lock"
	if parent := filepath.Dir(target); strings.EqualFold(filepath.Base(parent), "vms") {
		path = filepath.Join(parent+".create-locks", filepath.Base(target)+".lock")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if ok, err := filelock.TryLock(f); err != nil || !ok {
		_ = f.Close()
		return nil, fmt.Errorf("cannot lock VM directory %q: %w", target, errors.Join(busy, err))
	}
	if err := CheckCreateTarget(target); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// A standalone reims-ctl also leaves a creation marker until it publishes vm.toml.
func CheckCreateTarget(target string) error {
	entries, err := os.ReadDir(target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(entries) != 0 {
		return fmt.Errorf("VM directory %q is in use or not empty", target)
	}
	return nil
}

// PrefetchBootAssets lets the native utility retry a failed download, but
// never proceeds with creation after the caller canceled the operation.
func PrefetchBootAssets(ctx context.Context, enabled bool, fetch func() error, log func(string)) error {
	if err := ctx.Err(); err != nil || !enabled {
		return err
	}
	err := fetch()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	if err != nil {
		log("Pre-fetch boot assets skipped (reims-ctl will retry): " + err.Error())
	}
	return nil
}

// MacOSCreate holds the host-side options shared by both native entry points.
// Native installer types and the utility client stay in the composition roots.
type MacOSCreate struct {
	Target                     string
	Release                    string
	FromDisk                   bool
	Graphics                   string
	AutoResolution, Borderless *bool
	FixedMode                  bool
	Displays                   func() []host.DisplayInfo
	WriteRelease               func(dir, release string) error
	Log                        func(string)
}

func (c MacOSCreate) autoResolution() bool {
	return c.AutoResolution != nil && *c.AutoResolution && vmstart.SupportsAutoResolution(c.Graphics)
}

func (c MacOSCreate) Resolution(fallback string) string {
	if !c.autoResolution() {
		return fallback
	}
	resolution, _ := host.RecommendAutoResolution(host.PrimaryDisplayOf(c.Displays()), c.Borderless != nil && *c.Borderless, c.FixedMode)
	return resolution
}

// Record stores ownership before any optional settings. Show can fail after
// creation, in which case the locked target is the authoritative fallback.
func (c MacOSCreate) Record(directory string) (string, error) {
	if strings.TrimSpace(directory) == "" {
		directory = c.Target
	}
	if err := driver.WriteOwnerDriver(directory, driver.BuiltinReimsMacOSDriverID); err != nil {
		return "", fmt.Errorf("record VM driver ownership: %w", err)
	}
	if release := strings.TrimSpace(c.Release); !c.FromDisk && release != "" {
		if err := c.WriteRelease(directory, release); err != nil {
			c.Log(fmt.Sprintf("Warning: could not record macOS release (%s): %v", release, err))
		}
	}
	if c.autoResolution() {
		if _, err := vmstart.SaveVMAutoResolution(directory, true); err != nil {
			return directory, err
		}
	}
	return directory, nil
}

// CheckProvisionTarget is called under the deletion lock. A running VM may
// stage its first image but cannot replace one that may already be attached.
func CheckProvisionTarget(name, dir, state string, hasImage func(string) bool) error {
	if strings.TrimSpace(dir) == "" {
		return fmt.Errorf("VM %q directory is unavailable", name)
	}
	if (state == "running" || state == "paused") && hasImage(dir) {
		return fmt.Errorf("cannot overwrite existing REIMSPROV while VM %q is %s; stop the VM first", name, state)
	}
	return nil
}

// ProvisionOptions separates host bridge registration from the native
// installer. The CLI stages files offline without starting a desktop server.
type ProvisionOptions struct {
	Dir, Name, SharedDir string
	InstallTools         bool
	Validate             func() error
	Bridge               func() (*guesttools.Server, int, error)
	Register             func(*guesttools.Server, guesttools.VMConfig)
	Log                  func(string)
	Build                func() (string, error)
}

// PrepareProvision validates before staging secrets or registering Guest Tools.
// The native installer owns password hashing and image generation.
func PrepareProvision[T ~struct {
	Name string
	Mode uint32
	Data []byte
}](o ProvisionOptions, files *[]T) (string, error) {
	if err := o.Validate(); err != nil {
		return "", err
	}
	var staged guesttools.VMConfig
	build := func() (string, error) {
		path, err := o.Build()
		if err != nil {
			return path, err
		}
		return path, guesttools.RecordProvision(path, staged)
	}
	if !o.InstallTools {
		return build()
	}
	var srv *guesttools.Server
	var port int
	if o.Bridge != nil {
		var err error
		srv, port, err = o.Bridge()
		if err != nil {
			o.Log("Warning: skipped Guest Tools in REIMSPROV because Guest Tools bridge is unavailable: " + err.Error())
			return build()
		}
		if port <= 0 {
			o.Log("Warning: skipped Guest Tools in REIMSPROV because Guest Tools bridge port is unavailable.")
			return build()
		}
	}
	cfg, err := guestlink.Stage(srv, o.Dir, o.Name, o.SharedDir, port)
	if err != nil {
		o.Log("Warning: could not stage Guest Tools in REIMSPROV: " + err.Error())
		return build()
	}
	staged = cfg
	for _, file := range guesttools.ToolsProvisionFiles(cfg) {
		*files = append(*files, T(file))
	}
	path, err := build()
	if err != nil {
		return path, err
	}
	if err := guestlink.CommitStage(o.Dir, cfg); err != nil {
		return path, err
	}
	if srv != nil && o.Register != nil {
		o.Register(srv, cfg)
	}
	return path, nil
}
