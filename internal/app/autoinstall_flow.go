package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// AutoInstallerProviderView describes one enabled Sidecar plugin that provides
// unattended guest installation for a guest OS family.
type AutoInstallerProviderView struct {
	PluginID                 string   `json:"plugin_id"`
	ID                       string   `json:"id"`
	Title                    string   `json:"title"`
	Description              string   `json:"description,omitempty"`
	GuestFamilies            []string `json:"guest_families"`
	RequiresOfflineInstaller bool     `json:"requires_offline_installer,omitempty"`
	SecretSetting            string   `json:"secret_setting"`
}

// AutoInstallStartRequest carries Stage 0 preflight parameters submitted by the
// host Create Wizard or VM Detail Page. Password is encrypted directly into
// host DPAPI storage and never sent to the plugin or written to logs.
type AutoInstallStartRequest struct {
	PluginID             string `json:"plugin_id,omitempty"`
	DriverID             string `json:"driver_id,omitempty"`
	VMName               string `json:"vm_name"`
	Mode                 string `json:"mode,omitempty"` // "recovery_only" | "full"
	GuestLang            string `json:"guest_lang,omitempty"`
	FullName             string `json:"full_name"`
	AccountName          string `json:"account_name"`
	Password             string `json:"password"`
	Region               string `json:"region,omitempty"`
	Appearance           string `json:"appearance,omitempty"`
	AgeRange             string `json:"age_range,omitempty"`
	SLAAccepted          bool   `json:"sla_accepted"`
	SaveUnlockCredential bool   `json:"save_unlock_credential,omitempty"`
	OCRBackend           string `json:"ocr_backend,omitempty"`
	CustomOCRMirror      string `json:"custom_ocr_mirror,omitempty"`
	StartVMIfStopped     bool   `json:"start_vm_if_stopped,omitempty"`
}

// ListAutoInstallers returns enabled auto-installer plugins matching guestFamily
// (or all enabled providers when guestFamily is empty). Disabling a plugin
// immediately removes it from this list so the UI leaves zero residue.
func (a *App) ListAutoInstallers(guestFamily string) []AutoInstallerProviderView {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil || mgr.Registry() == nil {
		return nil
	}
	loc := string(a.computerUseLocale())
	items := mgr.Registry().AutoInstallersForFamily(guestFamily)
	out := make([]AutoInstallerProviderView, 0, len(items))
	for _, item := range items {
		secretKey := strings.TrimSpace(item.SecretSetting)
		if secretKey == "" {
			secretKey = "account_password"
		}
		out = append(out, AutoInstallerProviderView{
			PluginID:                 item.PluginID,
			ID:                       item.ID,
			Title:                    item.Title.Get(loc),
			Description:              item.Description.Get(loc),
			GuestFamilies:            append([]string(nil), item.GuestFamilies...),
			RequiresOfflineInstaller: item.RequiresOfflineInstaller,
			SecretSetting:            secretKey,
		})
	}
	return out
}

func (a *App) resolveAutoInstallerProvider(pluginID, guestFamily string) (*plugin.Manager, AutoInstallerProviderView, error) {
	a.mu.Lock()
	mgr := a.pluginMgr
	a.mu.Unlock()
	if mgr == nil || mgr.Registry() == nil {
		return nil, AutoInstallerProviderView{}, errors.New("plugin manager is unavailable")
	}
	providers := a.ListAutoInstallers(guestFamily)
	if len(providers) == 0 && guestFamily != "" {
		providers = a.ListAutoInstallers("")
	}
	if len(providers) == 0 {
		return nil, AutoInstallerProviderView{}, errors.New("no enabled auto-installer plugin is available")
	}
	pid := strings.TrimSpace(pluginID)
	if pid == "" {
		return mgr, providers[0], nil
	}
	for _, p := range providers {
		if p.PluginID == pid {
			return mgr, p, nil
		}
	}
	return nil, AutoInstallerProviderView{}, fmt.Errorf("auto-installer plugin %q is not enabled", pid)
}

func isPrintableASCIIPassword(s string) bool {
	if len(s) < 4 || len(s) > 256 {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r > 0x7E {
			return false
		}
	}
	return true
}

// PreflightAutoInstall queries the enabled auto-installer Sidecar for local OCR
// readiness and resumable checkpoint status.
func (a *App) PreflightAutoInstall(pluginID, driverID, vmName, guestLang string) (map[string]any, error) {
	mgr, provider, err := a.resolveAutoInstallerProvider(pluginID, "macos")
	if err != nil {
		return nil, err
	}
	vmKeyStr := ""
	if strings.TrimSpace(vmName) != "" {
		vmKeyStr = vmKeyForDriver(driverID, vmName)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var resp map[string]any
	err = mgr.CallSidecar(ctx, provider.PluginID, "autoinstall/preflight", map[string]any{
		"vm":         vmKeyStr,
		"guest_lang": guestLang,
	}, &resp)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		resp = map[string]any{}
	}
	resp["plugin_id"] = provider.PluginID
	return resp, nil
}

// StartAutoInstall configures host session & authorization (plus optional DPAPI
// account credentials and REIMSPROV provisioning in "full" mode), starts the VM
// if requested, and launches the Sidecar's state machine with screen input lock.
func (a *App) StartAutoInstall(req AutoInstallStartRequest) (map[string]any, error) {
	password := req.Password
	req.Password = ""
	defer func() { password = "" }()

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		if strings.TrimSpace(req.FullName) == "" && strings.TrimSpace(req.AccountName) == "" && password == "" {
			mode = "recovery_only"
		} else {
			mode = "full"
		}
	}
	if mode != "recovery_only" && mode != "full" {
		return nil, fmt.Errorf("unsupported auto-install mode %q", mode)
	}
	if !req.SLAAccepted {
		return nil, errors.New("explicit Apple SLA confirmation is required before starting auto-install")
	}
	if mode == "full" && !isPrintableASCIIPassword(password) {
		return nil, errors.New("password must be 4–256 printable ASCII characters")
	}
	vm, err := a.resolveVMInfo(req.DriverID, req.VMName)
	if err != nil {
		return nil, err
	}
	family := "macos"
	if vm.GuestOS != nil && vm.GuestOS.Family != "" {
		family = vm.GuestOS.Family
	}
	mgr, provider, err := a.resolveAutoInstallerProvider(req.PluginID, family)
	if err != nil {
		return nil, err
	}
	vmKeyStr := vm.Ref().Key()
	secretSetting := ""
	if mode == "full" {
		secretSetting = provider.SecretSetting
		if secretSetting == "" {
			secretSetting = "account_password"
		}
		// Encrypt password straight into host DPAPI storage (never passed in RPC payload).
		if err := mgr.SetSettings(provider.PluginID, vmKeyStr, map[string]any{
			secretSetting: password,
		}); err != nil {
			return nil, fmt.Errorf("store DPAPI password: %w", err)
		}
	}

	// Grant ephemeral per-VM console access and #105 protected-phase authorization
	// backed by the user's explicit host preflight confirmation, and lock VM input
	// against accidental physical mouse/keyboard interference while running.
	a.grantEphemeralVMAccess(provider.PluginID, vmKeyStr)
	phase := a.effectiveVMPhase(vm)
	if phase == driver.PhaseNormal {
		phase = driver.PhaseInstaller
	}
	a.GrantProtectedPhase(provider.PluginID, vmKeyStr, phase, 0, true)
	a.beginAgentSession(mgr, provider.PluginID, vm, provider.Title, "stage0_preflight", "lock", true)

	// Stage per-VM REIMSPROV (hash-only offline provisioning disk) before cold
	// start in full mode so offline install skips Setup Assistant & Keyboard Setup Assistant.
	if mode == "full" && family == "macos" && vm.Directory != "" && vm.State != "running" &&
		strings.TrimSpace(req.FullName) != "" && strings.TrimSpace(req.AccountName) != "" {
		if perr := a.prepareVMProvisionIfMissing(vm.Name, vm.Directory, ProvisionRequest{
			FullName:    strings.TrimSpace(req.FullName),
			AccountName: strings.TrimSpace(req.AccountName),
			Password:    password,
			Appearance:  strings.TrimSpace(req.Appearance),
			SLAAccepted: req.SLAAccepted,
		}); perr != nil {
			a.emitVMLog(vm.Name, "Warning: REIMSPROV provisioning skipped (continuing with OCR fallback): "+perr.Error())
		}
	}

	if req.StartVMIfStopped && vm.State != "running" {
		if err := a.StartVMWithDriver(vm.DriverID, vm.Name); err != nil {
			if secretSetting != "" {
				_ = mgr.SetSettings(provider.PluginID, vmKeyStr, map[string]any{secretSetting: ""})
			}
			_ = a.StopAgentSession(vm.DriverID, vm.Name)
			return nil, fmt.Errorf("start VM for auto-install: %w", err)
		}
	}

	guestLang := strings.TrimSpace(req.GuestLang)
	if guestLang == "" {
		guestLang = vmInfoString(vm, "guest_lang")
	}
	if guestLang == "" {
		guestLang = "zh-Hans:0"
	}

	payload := map[string]any{
		"vm":                     vmKeyStr,
		"mode":                   mode,
		"guest_lang":             guestLang,
		"full_name":              strings.TrimSpace(req.FullName),
		"account_name":           strings.TrimSpace(req.AccountName),
		"secret_setting":         secretSetting,
		"region":                 strings.TrimSpace(req.Region),
		"appearance":             strings.TrimSpace(req.Appearance),
		"age_range":              strings.TrimSpace(req.AgeRange),
		"sla_accepted":           req.SLAAccepted,
		"save_unlock_credential": mode == "full" && req.SaveUnlockCredential,
		"ocr_backend":            strings.TrimSpace(req.OCRBackend),
		"custom_ocr_mirror":      strings.TrimSpace(req.CustomOCRMirror),
		"has_provision_disk":     mode == "full" && a.hasVMProvisionDir(vm.Directory),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var resp map[string]any
	if err := mgr.CallSidecar(ctx, provider.PluginID, "autoinstall/start", payload, &resp); err != nil {
		if secretSetting != "" {
			_ = mgr.SetSettings(provider.PluginID, vmKeyStr, map[string]any{secretSetting: ""})
		}
		_ = a.StopAgentSession(vm.DriverID, vm.Name)
		return nil, err
	}
	if secretSetting != "" && !req.SaveUnlockCredential {
		go a.watchAutoInstallSecretCleanup(mgr, provider.PluginID, vmKeyStr, secretSetting)
	}
	if resp == nil {
		resp = map[string]any{}
	}
	resp["plugin_id"] = provider.PluginID
	return resp, nil
}

// watchAutoInstallSecretCleanup clears the temporary DPAPI password setting as
// soon as the auto-install run reaches completed/stopped/failed.
func (a *App) watchAutoInstallSecretCleanup(mgr *plugin.Manager, pluginID, vmKeyStr, secretSetting string) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	timeout := time.NewTimer(2 * time.Hour)
	defer timeout.Stop()
	for {
		select {
		case <-timeout.C:
			_ = mgr.SetSettings(pluginID, vmKeyStr, map[string]any{secretSetting: ""})
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			var st struct {
				Status string `json:"status"`
			}
			err := mgr.CallSidecar(ctx, pluginID, "autoinstall/status", map[string]any{"vm": vmKeyStr}, &st)
			cancel()
			if err != nil || st.Status == "completed" || st.Status == "stopped" || st.Status == "failed" || st.Status == "idle" {
				_ = mgr.SetSettings(pluginID, vmKeyStr, map[string]any{secretSetting: ""})
				a.revokeEphemeralVMAccess(pluginID, vmKeyStr)
				return
			}
		}
	}
}

// GetAutoInstallStatus queries the auto-installer Sidecar for one VM's progress.
func (a *App) GetAutoInstallStatus(pluginID, driverID, vmName string) (map[string]any, error) {
	mgr, provider, err := a.resolveAutoInstallerProvider(pluginID, "macos")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var resp map[string]any
	err = mgr.CallSidecar(ctx, provider.PluginID, "autoinstall/status", map[string]any{
		"vm": vmKeyForDriver(driverID, vmName),
	}, &resp)
	return resp, err
}

// ResumeAutoInstall resumes a paused_for_user or takeover-paused installation.
func (a *App) ResumeAutoInstall(pluginID, driverID, vmName string) (map[string]any, error) {
	mgr, provider, err := a.resolveAutoInstallerProvider(pluginID, "macos")
	if err != nil {
		return nil, err
	}
	vmKeyStr := vmKeyForDriver(driverID, vmName)
	a.grantEphemeralVMAccess(provider.PluginID, vmKeyStr)
	_ = a.ResumeAgentSession(driverID, vmName)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var resp map[string]any
	err = mgr.CallSidecar(ctx, provider.PluginID, "autoinstall/resume", map[string]any{
		"vm": vmKeyStr,
	}, &resp)
	return resp, err
}

// StopAutoInstall aborts the active auto-install session, revokes authorization,
// and clears the temporary DPAPI password setting.
func (a *App) StopAutoInstall(pluginID, driverID, vmName string) error {
	_ = a.StopAgentSession(driverID, vmName)
	mgr, provider, err := a.resolveAutoInstallerProvider(pluginID, "macos")
	if err != nil {
		return nil
	}
	vmKeyStr := vmKeyForDriver(driverID, vmName)
	secretSetting := provider.SecretSetting
	if secretSetting == "" {
		secretSetting = "account_password"
	}
	_ = mgr.SetSettings(provider.PluginID, vmKeyStr, map[string]any{secretSetting: ""})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = mgr.CallSidecar(ctx, provider.PluginID, "autoinstall/stop", map[string]any{"vm": vmKeyStr}, nil)
	return nil
}

// GetAutoInstallDiagnosticSummary returns a redacted unknown-page/error summary
// safe for the user to copy and share without exposing names, passwords, or images.
func (a *App) GetAutoInstallDiagnosticSummary(pluginID, driverID, vmName string) (map[string]any, error) {
	mgr, provider, err := a.resolveAutoInstallerProvider(pluginID, "macos")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var resp map[string]any
	err = mgr.CallSidecar(ctx, provider.PluginID, "autoinstall/diagnosticSummary", map[string]any{
		"vm": vmKeyForDriver(driverID, vmName),
	}, &resp)
	return resp, err
}

// DownloadAutoInstallOCR asks the auto-installer plugin to download RapidOCR ONNX fallback assets.
func (a *App) DownloadAutoInstallOCR(pluginID, customMirror string) (map[string]any, error) {
	mgr, provider, err := a.resolveAutoInstallerProvider(pluginID, "macos")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	var resp map[string]any
	err = mgr.CallSidecar(ctx, provider.PluginID, "autoinstall/downloadOCR", map[string]any{
		"custom_mirror": strings.TrimSpace(customMirror),
	}, &resp)
	return resp, err
}

// ImportAutoInstallOCRBundle imports a local RapidOCR .zip archive verified by SHA-256.
func (a *App) ImportAutoInstallOCRBundle(pluginID, zipPath, expectedSHA256 string) (map[string]any, error) {
	mgr, provider, err := a.resolveAutoInstallerProvider(pluginID, "macos")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var resp map[string]any
	err = mgr.CallSidecar(ctx, provider.PluginID, "autoinstall/importOCR", map[string]any{
		"zip_path": strings.TrimSpace(zipPath),
		"sha256":   strings.TrimSpace(expectedSHA256),
	}, &resp)
	return resp, err
}
