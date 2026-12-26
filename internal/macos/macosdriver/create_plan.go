package macosdriver

import (
	"context"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/reims"
)

var _ driver.CreatePlanProvider = (*ReimsMacOSDriver)(nil)

func (d *ReimsMacOSDriver) CreatePlan(_ context.Context, in driver.CreatePlanInput) (driver.CreatePlanSpec, error) {
	input := reims.CreatePlanInput{SourceMode: in.SourceMode, MacOSVersion: in.GuestVersion, Host: in.Host, Locale: i18n.Locale(in.Locale), ExistingNames: in.ExistingNames}
	if in.RuntimeCaps != nil {
		input.FixedModeSupported, input.CaptureSupported = in.RuntimeCaps()
	}
	p, err := reims.BuildCreatePlan(input)
	if err != nil {
		return driver.CreatePlanSpec{}, err
	}
	return driver.CreatePlanSpec{
		SourceMode: p.SourceMode, RecommendedName: p.RecommendedName, CPUs: p.CPUs, Memory: p.Memory,
		DiskSize: p.DiskSize, DiskController: p.DiskController, NetworkMode: p.NetworkMode, Network: p.Network,
		Desktop: &driver.DesktopDefaults{
			GuestVersion: p.MacOSVersion, Graphics: p.Graphics, GPU: p.GPU, Resolution: p.Resolution,
			AutoResolution: p.AutoResolution, GuestLang: p.GuestLang, Displays: p.Displays, Borderless: p.Borderless,
			Audio: p.Audio, Logs: p.Logs, SSHPort: p.SSHPort, Capture: p.Capture,
		},
	}, nil
}
