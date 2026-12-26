package driver

import (
	"context"

	"github.com/Nwflower/reims-go/internal/host"
)

// CreatePlanInput carries deterministic, read-only host and workspace context
// for a guest driver to compute recommended VM creation defaults.
type CreatePlanInput struct {
	GuestVersion string `json:"-"`
	// RuntimeCaps is lazy so drivers that do not use the active runtime never probe it.
	RuntimeCaps   func() (fixedMode, capture bool) `json:"-"`
	DriverID      string                           `json:"driver_id,omitempty"`
	SourceMode    string                           `json:"source_mode,omitempty"`
	Distro        string                           `json:"distro,omitempty"`
	Host          host.Report                      `json:"host,omitempty"`
	Locale        string                           `json:"locale,omitempty"`
	ExistingNames []string                         `json:"existing_names,omitempty"`
}

// DesktopDefaults carries local GUI defaults without extending the sidecar protocol.
type DesktopDefaults struct {
	GuestVersion, Graphics, GPU, Resolution, GuestLang string
	AutoResolution, Borderless, Audio, Logs            bool
	Displays, SSHPort                                  int
	Capture                                            *bool
}

// CreatePlanSpec describes recommended creation defaults.
type CreatePlanSpec struct {
	Desktop              *DesktopDefaults `json:"-"`
	SourceMode           string           `json:"source_mode,omitempty"`
	SupportedSourceModes []string         `json:"supported_source_modes,omitempty"`
	RecommendedName      string           `json:"recommended_name,omitempty"`
	CPUs                 int              `json:"cpus,omitempty"`
	Memory               string           `json:"memory,omitempty"`
	DiskSize             string           `json:"disk_size,omitempty"`
	DiskController       string           `json:"disk_controller,omitempty"`
	NetworkMode          string           `json:"network_mode,omitempty"`
	Network              bool             `json:"network"`
	HostReady            bool             `json:"host_ready"`
	HostReadinessReason  string           `json:"host_readiness_reason,omitempty"`
	Options              map[string]any   `json:"options,omitempty"`
}

// CreatePlanProvider is an optional interface for guest drivers that provide
// deterministic, read-only creation defaults for App.GetCreatePlan.
type CreatePlanProvider interface {
	CreatePlan(ctx context.Context, in CreatePlanInput) (CreatePlanSpec, error)
}

// CreatePlanProviderOf returns d as a CreatePlanProvider only when d implements
// the interface and explicitly declares CapCreatePlan (D3 capability gate).
func CreatePlanProviderOf(d Driver) (CreatePlanProvider, bool) {
	if d == nil {
		return nil, false
	}
	p, ok := d.(CreatePlanProvider)
	if !ok || !HasCapability(d.Capabilities(), CapCreatePlan) {
		return nil, false
	}
	return p, true
}
