package driver

import (
	"context"
	"errors"
	"time"

	"github.com/Nwflower/reims-go/internal/plugin"
)

const (
	InstallStageRestorePending = "restore_pending"
	InstallStageRestoring      = "restoring"
	InstallStageFirstBoot      = "first_boot"
	InstallStageSetupAssistant = "setup_assistant"
	InstallStageReady          = "ready"
)

// ErrAlreadySupervised reports that another process or goroutine already holds
// the installation supervisor lock for the VM.
var ErrAlreadySupervised = errors.New("Stambha installation is already being supervised")

// InstallProgress summarizes one IPSW installation or first-boot segment.
type InstallProgress struct {
	Stage               string
	Step                string
	PhaseKey            string
	Summary             plugin.LocalizedText
	Percent             int
	ElapsedSec          int
	ImageDoneMiB        int64
	ImageTotalMiB       int64
	GuestMemMiB         int
	Headless            bool
	CompleteMarkerSeen  bool
	BundleRepairRestart bool
	RestartCode15       bool
	WatchdogReset       bool
	PowerOff            bool
	FrameReady          bool
	LanguageOrSetupSeen bool
	DesktopOrLoginReady bool
	FailureReason       string
}

// InstallUpdate is emitted by SuperviseInstall when progress or boot state changes.
type InstallUpdate struct {
	Progress  InstallProgress
	PID       int
	BootCount int
	Done      bool
}

// SuperviseOptions configures SuperviseInstall for production or fast unit tests.
type SuperviseOptions struct {
	StartNext             func(context.Context) error
	OnUpdate              func(InstallUpdate)
	StopAtFrameReady      bool
	StopAtFirstFrame      bool
	ObserveOnly           bool
	PollInterval          time.Duration
	RestoreTimeout        time.Duration
	RestoreSilenceTimeout time.Duration
	FirstBootTimeout      time.Duration
	LivePID               func(dir string) (int, error)
	KillProcess           func(dir string) error
	Now                   func() time.Time
}
