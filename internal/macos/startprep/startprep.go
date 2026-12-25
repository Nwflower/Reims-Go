// Package startprep runs macOS VM pre-launch checks and OpenCore/disk
// preparation shared by the desktop window and direct CLI launches.
package startprep

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

// Prep runs start preparation against the active runtime. Log receives one
// human-readable line per step; the GUI routes it to the VM's log panel, the
// CLI to stderr.
type Prep struct {
	Client  *reims.Client
	Runtime rt.Installed
	cfg     config.Config
	log     func(string)
}

// New resolves the active runtime for cfg. It fails when none is installed.
func New(cfg config.Config, log func(string)) (*Prep, error) {
	active, err := rt.ResolveActive(&cfg)
	if err != nil || active == nil {
		return nil, fmt.Errorf("%s", i18n.T(cfg.Locale, "err.runtime_not_installed"))
	}
	if log == nil {
		log = func(string) {}
	}
	return &Prep{Client: reims.NewClient(&cfg, *active), Runtime: *active, cfg: cfg, log: log}, nil
}

// CheckVirtualization refuses to start a VM when the host hypervisor is not
// ready, dispatching by host capability provider (WHPX on Windows, KVM on Linux).
func (p *Prep) CheckVirtualization(rep host.Report) error {
	if rep.Capabilities.Provider == host.ProviderKVM || (rep.Capabilities.Provider == "" && rep.KVM != "" && rep.KVM != host.KVMUnsupported) {
		return p.checkKVM(rep)
	}
	return p.CheckWHPX(rep)
}

func (p *Prep) checkKVM(rep host.Report) error {
	state := rep.KVM
	if state == "" {
		state = host.ProbeKVM()
	}
	switch state {
	case host.KVMReady:
		return nil
	case host.KVMMissing:
		return fmt.Errorf("%s", i18n.T(p.cfg.Locale, "err.kvm_missing"))
	case host.KVMPermission:
		return fmt.Errorf("%s", i18n.T(p.cfg.Locale, "err.kvm_permission"))
	case host.KVMNoVirt:
		return fmt.Errorf("%s", i18n.T(p.cfg.Locale, "err.kvm_no_virt"))
	default:
		return fmt.Errorf("%s", i18n.T(p.cfg.Locale, "err.kvm_unsupported"))
	}
}

// CheckWHPX refuses to start a VM when Windows Hypervisor Platform is not
// ready. Without it QEMU aborts with "WHPX: No accelerator found, hr=00000000"
// followed by "failed to initialize whpx: No space left on device" (-ENOSPC),
// which misleads users into checking disk space.
func (p *Prep) CheckWHPX(rep host.Report) error {
	switch rep.WHPX {
	case host.WHPXReady:
		return nil
	case host.WHPXMissing:
		return fmt.Errorf("%s", i18n.T(p.cfg.Locale, "err.whpx_missing"))
	case host.WHPXHypervisorOff:
		return fmt.Errorf("%s", i18n.T(p.cfg.Locale, "err.whpx_hypervisor_off"))
	case host.WHPXNoHypervisor:
		return fmt.Errorf("%s", i18n.T(p.cfg.Locale, "err.whpx_no_hypervisor"))
	default:
		return fmt.Errorf("%s", i18n.T(p.cfg.Locale, "err.whpx_unsupported"))
	}
}

// CheckMemory refuses to start a VM whose guest RAM cannot be committed right
// now, avoiding QEMU's opaque "Cannot set up guest memory 'ram'" exit.
func (p *Prep) CheckMemory(memory string, rep host.Report) error {
	avail, ok := host.CommitAvailGB()
	if !ok {
		return nil
	}
	memGB, ok := reims.ParseSizeGB(memory)
	if !ok || memGB+host.StartMarginGB <= avail {
		return nil
	}
	return fmt.Errorf("%s", i18n.T(p.cfg.Locale, "err.commit_memory", memGB+host.StartMarginGB, memGB, avail, host.RecommendedMemoryGB(rep)))
}

// ApplyGuestLang saves the VM's macOS prev-lang:kbd preference and, when the
// VM is stopped, writes it into the OpenCore image right away. A running VM
// gets it on its next start (ReplayGuestLang). An empty lang is a no-op.
func (p *Prep) ApplyGuestLang(ctx context.Context, vmDir, lang string, running bool) error {
	norm, err := opencore.NormalizeGuestLang(lang)
	if err != nil || norm == "" {
		return err
	}
	if err := opencore.WriteSavedGuestLang(vmDir, norm); err != nil {
		return err
	}
	if running {
		p.log(fmt.Sprintf("Scheduled macOS boot/recovery language (%s) for next start", norm))
		return nil
	}
	return p.patchGuestLang(ctx, vmDir, norm)
}

// ReplayGuestLang re-applies the saved language after anything that rebuilds
// the OpenCore image (update-opencore, a graphics switch, a clone) and before
// every start. Failures are logged, not returned: the VM still boots.
func (p *Prep) ReplayGuestLang(ctx context.Context, vmDir string) {
	saved := opencore.ReadSavedGuestLang(vmDir)
	if saved == "" {
		return
	}
	if err := p.patchGuestLang(ctx, vmDir, saved); err != nil {
		p.log(fmt.Sprintf("Warning: could not apply macOS language (%s) to OpenCore: %v", saved, err))
	}
}

func (p *Prep) patchGuestLang(ctx context.Context, vmDir, lang string) error {
	ocPath := opencore.ResolveOpenCorePath(vmDir)
	if ocPath == "" {
		return nil
	}
	changed, err := opencore.PatchImagePrevLang(ctx, ocPath, lang, p.Runtime.QemuImgPath(), p.Client.Env)
	if err != nil {
		return err
	}
	if changed {
		p.log(fmt.Sprintf("Applied macOS boot/recovery language (%s) to OpenCore NVRAM", lang))
	}
	return nil
}

const recoveryMarkerFile = ".reims-go-recovery-picker"

// ReadRecoveryMarker returns the VM's pending recovery boot-picker state:
// "want" (enable on next start), "on" (enabled), "restore" (disable on next
// start) or "" (none).
func ReadRecoveryMarker(vmDir string) string {
	if vmDir == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(vmDir, recoveryMarkerFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// IsRecoveryMarkerActive reports whether vmDir is currently in or scheduled to
// enter recovery mode ("on" or "want"), excluding "restore" (exiting recovery).
func IsRecoveryMarkerActive(vmDir string) bool {
	m := ReadRecoveryMarker(vmDir)
	return m == "on" || m == "want"
}

// WriteRecoveryMarker records state; "" removes the marker.
func WriteRecoveryMarker(vmDir, state string) {
	if vmDir == "" {
		return
	}
	p := filepath.Join(vmDir, recoveryMarkerFile)
	if state == "" {
		_ = os.Remove(p)
		return
	}
	_ = os.WriteFile(p, []byte(state), 0o644)
}
