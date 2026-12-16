package goldengate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

// GuestToolsHooks connects GoldenGateDriver to the host's Guest Tools builder
// without coupling internal/macos to internal/guesttools.
type GuestToolsHooks struct {
	BuildImage func(vmName, vmDir string) error
	ImagePath  func(vmName string) string
}

func (d *GoldenGateDriver) SetGuestToolsHooks(h GuestToolsHooks) {
	d.guestTools = h
}

// TweaksCommandScript returns the Golden Gate guest stability script
// (METAL_ERROR_MODE, pmset sleep disable, and hao CLI symlinks).
func TweaksCommandScript() string {
	return strings.ReplaceAll(goldenGateTweaksScript, "\r\n", "\n")
}

func (p ggProfile) mountGuestToolsDisk() bool {
	if p.GuestToolsDisk == nil {
		return true
	}
	return *p.GuestToolsDisk
}

func (d *GoldenGateDriver) prepareGuestToolsForStart(vmDir, vmName string, mountDisk bool) (imgPath string, warn string) {
	if d.guestTools.BuildImage == nil {
		return "", ""
	}
	if err := d.guestTools.BuildImage(vmName, vmDir); err != nil {
		return "", fmt.Sprintf("Warning: could not prepare REIMSTOOLS (%v)", err)
	}
	if !mountDisk || d.guestTools.ImagePath == nil {
		return "", ""
	}
	return strings.TrimSpace(d.guestTools.ImagePath(vmName)), ""
}

func (d *GoldenGateDriver) updatedProfile(dir string, changes map[string]any) (ggProfile, error) {
	p, err := readGGProfile(dir)
	if err != nil {
		return p, err
	}
	for k, v := range changes {
		switch k {
		case "memory":
			s, _ := v.(string)
			gb, ok := reims.ParseSizeGB(s)
			if !ok || gb < 8 || gb > 256 {
				return p, errors.New("Golden Gate requires 8–256 GB of VM memory")
			}
			p.MemoryMiB = int(gb * 1024)
		case "cpus":
			c, ok := asInt(v)
			if !ok || c < 1 || c > 64 {
				return p, errors.New("Golden Gate supports 1–64 CPU cores")
			}
			p.CPUs = c
		case "resolution":
			s, _ := v.(string)
			s = strings.TrimSpace(s)
			if !reRes.MatchString(s) {
				return p, fmt.Errorf("invalid display resolution %q", s)
			}
			p.Resolution = s
		case "gpu":
			s, _ := v.(string)
			if err := validateGPUSelector(s); err != nil {
				return p, err
			}
			p.GPU = strings.TrimSpace(s)
		case "amd_unified_layer":
			b, ok := v.(bool)
			if !ok {
				return p, errors.New("amd_unified_layer must be a boolean")
			}
			p.AMDUnifiedLayer = b
		case "guest_tools_disk":
			b, ok := v.(bool)
			if !ok {
				return p, errors.New("guest_tools_disk must be a boolean")
			}
			val := b
			p.GuestToolsDisk = &val
		case "tools_iso":
			s, _ := v.(string)
			p.ToolsISO = strings.TrimSpace(s)
		default:
			return p, fmt.Errorf("setting %q cannot be changed on this Golden Gate VM", k)
		}
	}
	return p, validateProfileMedia(p)
}

func (d *GoldenGateDriver) ValidateSet(ctx context.Context, req driver.SetRequest) []driver.ValidationIssue {
	info, err := d.Show(ctx, req.Name)
	if err == nil && info.State != "stopped" {
		err = errors.New("stop the Golden Gate VM before editing its settings")
	}
	if err == nil {
		_, err = d.updatedProfile(info.Directory, req.Changes)
	}
	if err != nil {
		return []driver.ValidationIssue{{Field: "settings", Message: err.Error()}}
	}
	return nil
}

func (d *GoldenGateDriver) Set(_ context.Context, req driver.SetRequest, _, _ io.Writer) error {
	return d.withVM(req.Name, func(dir string, proc ggProcess) error {
		if proc.PID != 0 {
			return errors.New("stop the Golden Gate VM before editing its settings")
		}
		updated, err := d.updatedProfile(dir, req.Changes)
		if err != nil {
			return err
		}
		return driver.WriteVMRecord(dir, profileFile, updated)
	})
}
