package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// AutoInstallerProviderView describes one enabled built-in or Sidecar plugin
// that provides unattended guest installation for a guest OS family.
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
// host credential storage and never sent to the plugin or written to logs.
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
	InstallGuestTools    *bool  `json:"install_guest_tools,omitempty"`
	OCRBackend           string `json:"ocr_backend,omitempty"`
	StartVMIfStopped     bool   `json:"start_vm_if_stopped,omitempty"`
}

// ListAutoInstallers returns enabled auto-installer plugins matching guestFamily
// (or all enabled providers when guestFamily is empty). Disabling a plugin
// immediately removes it from this list so the UI leaves zero residue.
func (a *App) listAutoInstallersFrom(mgr *plugin.Manager, guestFamily string) []AutoInstallerProviderView {
	if mgr == nil || mgr.Registry() == nil {
		return nil
	}
	loc := string(a.computerUseLocale())
	items := mgr.Registry().AutoInstallersForFamily(guestFamily)
	out := make([]AutoInstallerProviderView, 0, len(items))
	for _, item := range items {
		secretKey := strings.TrimSpace(item.SecretSetting)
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

func (a *App) ListAutoInstallers(guestFamily string) []AutoInstallerProviderView {
	mgr := a.currentPlugins().pluginMgr
	return a.listAutoInstallersFrom(mgr, guestFamily)
}

func providerSupportsGuestFamily(p AutoInstallerProviderView, guestFamily string) bool {
	if guestFamily == "" || len(p.GuestFamilies) == 0 {
		return true
	}
	for _, fam := range p.GuestFamilies {
		fam = strings.TrimSpace(fam)
		if fam == "*" || strings.EqualFold(fam, guestFamily) {
			return true
		}
	}
	return false
}

func (a *App) resolveAutoInstallerProviderFrom(mgr *plugin.Manager, pluginID, guestFamily string) (AutoInstallerProviderView, error) {
	if mgr == nil || mgr.Registry() == nil {
		return AutoInstallerProviderView{}, errors.New("plugin manager is unavailable")
	}
	pid := strings.TrimSpace(pluginID)
	if pid != "" {
		foundPlugin := false
		for _, p := range a.listAutoInstallersFrom(mgr, "") {
			if p.PluginID != pid {
				continue
			}
			foundPlugin = true
			if providerSupportsGuestFamily(p, guestFamily) {
				return p, nil
			}
		}
		if foundPlugin {
			return AutoInstallerProviderView{}, fmt.Errorf("auto-installer plugin %q does not support guest family %q", pid, guestFamily)
		}
		return AutoInstallerProviderView{}, fmt.Errorf("auto-installer plugin %q is not enabled", pid)
	}
	providers := a.listAutoInstallersFrom(mgr, guestFamily)
	filtered := guestFamily != "" && len(providers) > 0
	if !filtered && guestFamily != "" {
		providers = a.listAutoInstallersFrom(mgr, "")
	}
	if len(providers) == 0 {
		return AutoInstallerProviderView{}, errors.New("no enabled auto-installer plugin is available")
	}
	if !filtered && len(providers) > 1 {
		return AutoInstallerProviderView{}, errors.New("multiple auto-installer plugins are enabled; specify plugin_id")
	}
	return providers[0], nil
}

func (a *App) resolveAutoInstallerProvider(pluginID, guestFamily string) (*plugin.Manager, AutoInstallerProviderView, error) {
	mgr := a.currentPlugins().pluginMgr
	p, err := a.resolveAutoInstallerProviderFrom(mgr, pluginID, guestFamily)
	if err != nil {
		return nil, AutoInstallerProviderView{}, err
	}
	return mgr, p, nil
}

// PreflightAutoInstall queries the enabled auto-installer plugin for local OCR
// readiness and resumable checkpoint status.
func (a *App) PreflightAutoInstall(pluginID, driverID, vmName, guestLang string) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	vm := driver.VMInfo{DriverID: driverID}
	if strings.TrimSpace(vmName) != "" {
		if resolved, err := a.resolveVMInfoContext(ctx, driverID, vmName); err == nil {
			vm = resolved
		}
	}
	if err := a.validateAutoInstallTarget(vm); err != nil {
		return nil, err
	}
	mgr, provider, err := a.resolveAutoInstallerProvider(pluginID, guestFamilyForVMInfo(vm))
	if err != nil {
		return nil, err
	}
	vmKeyStr := ""
	if strings.TrimSpace(vmName) != "" {
		vmKeyStr = vmKeyForDriver(driverID, vmName)
	}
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

func authorizeAutoInstall(broker *plugin.Broker, pluginID string) error {
	if broker != nil {
		for _, perm := range []string{"vm:read", "vm:screen", "qmp:write", "vm:control"} {
			if err := broker.Authorize(pluginID, perm); err != nil {
				return err
			}
		}
	}
	return nil
}

// StartAutoInstall configures host session & authorization (plus optional host-protected
// account credentials and REIMSPROV provisioning in "full" mode), starts the VM
// if requested, and launches the auto-installer's state machine with screen input lock.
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
		if autoInstallGuestFamily(req.DriverID) == "macos" {
			return nil, errors.New("explicit Apple SLA confirmation is required before starting auto-install")
		}
		return nil, errors.New("explicit OS license confirmation is required before starting auto-install")
	}
	if mode == "full" && !isPrintableASCIIPassword(password) {
		return nil, errors.New("password must be 4–256 printable ASCII characters")
	}
	guard := a.capturePluginGenGuard(nil)
	vm, err := a.resolveVMInfo(req.DriverID, req.VMName)
	if err != nil {
		return nil, err
	}
	if err := a.validateAutoInstallTarget(vm); err != nil {
		return nil, err
	}
	family := guestFamilyForVMInfo(vm)
	mgr, provider, err := a.resolveAutoInstallerProvider(req.PluginID, family)
	if err != nil {
		if vm.State == "running" {
			a.restoreManualInstallGuideFallback(vm.DriverID, vm.Name)
		}
		return nil, err
	}
	if guard == nil || mgr != guard.mgr {
		return nil, control.ErrHostNotReady
	}
	guard.vmRef, guard.vmDir = vm.Ref(), vm.Directory
	if err := a.verifyControlResumeGuard(guard); err != nil {
		return nil, err
	}
	if err := a.enforceAutoInstallStartRequirements(provider, vm, guard); err != nil {
		return nil, err
	}
	if perr := authorizeAutoInstall(mgr.Broker(), provider.PluginID); perr != nil {
		if vm.State == "running" && a.verifyControlResumeGuard(guard) == nil {
			a.restoreManualInstallGuideFallback(vm.DriverID, vm.Name)
		}
		return nil, perr
	}
	vmKeyStr := vm.Ref().Key()
	var rollback []func()
	defer func() {
		for i := len(rollback) - 1; i >= 0; i-- {
			rollback[i]()
		}
	}()
	secretSetting := ""
	if mode == "full" {
		secretSetting = strings.TrimSpace(provider.SecretSetting)
		if err := validatePluginSecretSetting(mgr, provider.PluginID, secretSetting); err != nil {
			return nil, err
		}
		if err := a.verifyControlResumeGuard(guard); err != nil {
			return nil, err
		}
		// Encrypt password straight into host credential storage (never passed in RPC payload).
		if err := mgr.SetSecretSetting(provider.PluginID, vmKeyStr, secretSetting, password); err != nil {
			return nil, fmt.Errorf("store host-protected password: %w", err)
		}
		rollback = append(rollback, func() {
			if a.verifyControlResumeGuard(guard) == nil && !a.hasActiveAgentSession(vmKeyStr) {
				_ = mgr.SetSecretSetting(provider.PluginID, vmKeyStr, secretSetting, "")
			}
		})
	}

	// Grant ephemeral per-VM console access and #105 protected-phase authorization
	// backed by the user's explicit host preflight confirmation, and lock VM input
	// against accidental physical mouse/keyboard interference while running.
	ephemeralToken, err := a.grantEphemeralVMAccessGuarded(provider.PluginID, vmKeyStr, guard)
	if err != nil {
		return nil, err
	}
	rollback = append(rollback, func() {
		a.revokeEphemeralVMAccessGuarded(provider.PluginID, vmKeyStr, ephemeralToken, guard)
	})
	phase := a.effectiveVMPhase(vm)
	if phase == driver.PhaseNormal {
		phase = driver.PhaseInstaller
	}
	phaseToken, err := a.grantProtectedPhaseGuarded(mgr, provider.PluginID, vmKeyStr, phase, 0, true, guard)
	if err != nil {
		return nil, err
	}
	reason := "start_aborted"
	rollback = append(rollback, func() {
		a.revokeProtectedPhase(phaseRevocation{mgr: mgr, pluginID: provider.PluginID, vmKey: vmKeyStr, token: phaseToken, guard: guard}, reason)
	})
	session := sessionOptions{
		autoInstall: true, label: provider.Title, stage: "stage0_preflight",
		mode: mode, secretKey: secretSetting, saveUnlock: mode == "full" && req.SaveUnlockCredential,
	}
	if _, _, _, err := a.beginAgentSessionGuarded(mgr, provider.PluginID, vm, session, guard); err != nil {
		return nil, err
	}
	rollback = append(rollback, func() {
		_ = a.stopAgentSessionGuarded(mgr, vm.DriverID, vm.Name, guard, ephemeralToken)
	})

	// Stage (or rebuild) per-VM REIMSPROV (hash-only offline provisioning disk)
	// before cold start in full mode under the shared migration-use lock and
	// generation guard so a concurrent data-root migration can never race with
	// writing into the source VM directory.
	if mode == "full" && family == "macos" && vm.Directory != "" && vm.State != "running" &&
		strings.TrimSpace(req.FullName) != "" && strings.TrimSpace(req.AccountName) != "" {
		releaseUse, uerr := a.beginVMStartGuarded(guard)
		if uerr != nil {
			return nil, uerr
		}
		provReq := ProvisionRequest{
			FullName:          strings.TrimSpace(req.FullName),
			AccountName:       strings.TrimSpace(req.AccountName),
			Password:          password,
			Appearance:        strings.TrimSpace(req.Appearance),
			SLAAccepted:       req.SLAAccepted,
			InstallGuestTools: req.InstallGuestTools,
		}
		var perr error
		if vm.DriverID == "" || vm.DriverID == driver.BuiltinReimsMacOSDriverID {
			perr = a.PrepareVMProvision(vm.Name, provReq)
		} else {
			perr = a.prepareVMProvisionForDir(vm.Name, vm.Directory, provReq)
		}
		releaseUse()
		if perr != nil {
			a.emitVMLog(vm.Name, "Warning: REIMSPROV provisioning skipped (continuing with OCR fallback): "+perr.Error())
		}
	}

	if req.StartVMIfStopped && vm.State != "running" {
		if err := a.startVMGuarded(vm.DriverID, vm.Name, guard); err != nil {
			reason = "start_failed"
			return nil, fmt.Errorf("start VM for auto-install: %w", err)
		}
		// Ensure the protected-phase grant stays active after cold start even if
		// an early poll tick observed the VM stopped before QEMU launched.
		newPhaseToken, gerr := a.grantProtectedPhaseGuarded(mgr, provider.PluginID, vmKeyStr, phase, 0, true, guard)
		if gerr != nil {
			return nil, gerr
		}
		phaseToken = newPhaseToken
		// Immediately bind the newly launched VM PID to the floating island and input shield.
		a.refreshActiveAgentSessionAfterStart(vmKeyStr)
	}

	if err := a.verifyControlResumeGuard(guard); err != nil {
		return nil, err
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
		"has_provision_disk":     mode == "full" && a.hasVMProvisionDir(vm.Directory),
	}
	ctx, cancel := context.WithTimeout(guard.lifetime, 20*time.Second)
	defer cancel()
	var resp map[string]any
	if err := mgr.CallSidecar(ctx, provider.PluginID, "autoinstall/start", payload, &resp); err != nil {
		reason = "start_failed"
		return nil, err
	}
	watchCtx, watchGen, ok := a.startAutoInstallSessionWatchGuarded(vmKeyStr, provider.PluginID, guard)
	if !ok {
		reason = "watch_failed"
		return nil, errors.New("could not start auto-install session watcher")
	}
	rollback = nil
	go a.watchAutoInstallSession(watchCtx, watchGen, mgr, provider.PluginID, vmKeyStr, secretSetting, secretSetting != "" && !req.SaveUnlockCredential)
	if resp == nil {
		resp = map[string]any{}
	}
	resp["plugin_id"] = provider.PluginID
	return resp, nil
}

var autoInstallWatchInterval = 3 * time.Second

// watchAutoInstallSession monitors an auto-install run so temporary host-protected
// credentials are cleared and any lingering host session (for example if an
// external plugin exits or fails after permission denial without calling
// host/session.end) is ended cleanly to restore the manual installation guide.
func (a *App) watchAutoInstallSession(watchCtx context.Context, watchGen uint64, mgr *plugin.Manager, pluginID, vmKeyStr, secretSetting string, clearSecret bool) {
	ticker := time.NewTicker(autoInstallWatchInterval)
	defer ticker.Stop()
	timeout := time.NewTimer(2 * time.Hour)
	defer timeout.Stop()
	var watchDone <-chan struct{}
	if watchCtx != nil {
		watchDone = watchCtx.Done()
	}
	consecutiveErrs := 0
	for {
		select {
		case <-watchDone:
			return
		case <-timeout.C:
			a.finishAutoInstallSessionForWatch(mgr, pluginID, vmKeyStr, watchGen, secretSetting, clearSecret, "", "", "timeout", false)
			return
		case <-ticker.C:
			if !a.isCurrentAutoInstallSessionWatch(vmKeyStr, pluginID, watchGen) {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			var st struct {
				Status  string `json:"status"`
				Stage   string `json:"stage"`
				Message string `json:"message"`
			}
			err := mgr.CallSidecar(ctx, pluginID, "autoinstall/status", map[string]any{"vm": vmKeyStr}, &st)
			cancel()
			if !a.isCurrentAutoInstallSessionWatch(vmKeyStr, pluginID, watchGen) {
				return
			}
			if err != nil {
				consecutiveErrs++
				if consecutiveErrs < 3 {
					continue
				}
			} else {
				consecutiveErrs = 0
				if st.Stage != "" || st.Message != "" {
					if !a.syncAutoInstallSessionProgressForWatch(vmKeyStr, pluginID, watchGen, st.Stage, st.Message) {
						return
					}
				}
			}
			if err != nil || st.Status == "completed" || st.Status == "stopped" || st.Status == "failed" || st.Status == "idle" {
				completed := err == nil && st.Status == "completed"
				status := strings.TrimSpace(st.Status)
				if err != nil || status == "" || status == "idle" {
					status = "failed"
				}
				a.finishAutoInstallSessionForWatch(mgr, pluginID, vmKeyStr, watchGen, secretSetting, clearSecret, status, st.Message, "autoinstall_"+status, completed)
				return
			}
		}
	}
}

// listAutoInstallStatuses returns all live and persisted auto-install runs for
// the selected provider (used by CLI control-pipe status queries without a VM).
func (a *App) listAutoInstallStatuses(pluginID string) (map[string]any, error) {
	mgr, provider, err := a.resolveAutoInstallerProvider(pluginID, "")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var resp map[string]any
	if err := mgr.CallSidecar(ctx, provider.PluginID, "autoinstall/status", map[string]any{"vm": ""}, &resp); err != nil {
		return nil, err
	}
	if resp == nil {
		resp = map[string]any{"runs": []any{}}
	}
	return resp, nil
}

// GetAutoInstallStatus queries the auto-installer plugin for one VM's progress.
func (a *App) GetAutoInstallStatus(pluginID, driverID, vmName string) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if strings.TrimSpace(pluginID) == "" {
		pluginID = a.activeAgentSessionPluginID(driverID, vmName)
	}
	mgr, provider, err := a.resolveAutoInstallerProvider(pluginID, a.autoInstallGuestFamilyForVM(ctx, driverID, vmName))
	if err != nil {
		return nil, err
	}
	vmKeyStr := vmKeyForDriver(driverID, vmName)
	var resp map[string]any
	err = mgr.CallSidecar(ctx, provider.PluginID, "autoinstall/status", map[string]any{
		"vm": vmKeyStr,
	}, &resp)
	if err == nil && resp != nil {
		stage, _ := resp["stage"].(string)
		msg, _ := resp["message"].(string)
		if stage != "" {
			if existing, _ := resp["stage_label"].(string); existing == "" {
				if label := stageKnownName(a.computerUseLocale(), stage); label != "" {
					resp["stage_label"] = label
				}
			}
		}
		a.syncAutoInstallSessionProgress(vmKeyStr, provider.PluginID, stage, msg)
	}
	return resp, err
}

func (a *App) autoInstallResumeVMContext(ctx context.Context, driverID, vmName string) (driver.VMInfo, error) {
	vm, err := a.resolveVMInfoContext(ctx, driverID, vmName)
	if err != nil {
		return driver.VMInfo{}, err
	}
	return vm, a.validateAutoInstallTarget(vm)
}

// resumeAutoInstallFromControl handles `resume` requests arriving over the
// local named-pipe control channel (e.g. `reims-go vm autoinstall resume`).
// Because any same-user process (including an L3 sidecar plugin) can connect to
// the named pipe, this path requires explicit desktop UI confirmation before
// granting ephemeral VM access, protected-phase authorization, or clearing
// host-initiated pauses. Approval is bound to the exact plugin/data-root
// generation and VM target active when the confirmation was requested.
func (a *App) resumeAutoInstallFromControl(ctx context.Context, pluginID, driverID, vmName string) (map[string]any, error) {
	guard, err := a.captureControlGuard(ctx)
	if err != nil {
		return nil, err
	}
	vmInfo, err := a.autoInstallResumeVMContext(ctx, driverID, vmName)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(pluginID) == "" {
		pluginID = a.activeAgentSessionPluginID(vmInfo.DriverID, vmInfo.Name)
	}
	mgr := guard.mgr
	provider, err := a.resolveAutoInstallerProviderFrom(mgr, pluginID, guestFamilyForVMInfo(vmInfo))
	if err != nil {
		return nil, err
	}
	if perr := authorizeAutoInstall(mgr.Broker(), provider.PluginID); perr != nil {
		return nil, perr
	}
	guard.vmRef, guard.vmDir = vmInfo.Ref(), vmInfo.Directory
	if err := a.verifyControlResumeGuard(guard); err != nil {
		return nil, err
	}
	phase := a.effectiveVMPhase(vmInfo)
	if phase != driver.PhaseInstaller && phase != driver.PhaseRecovery {
		phase = driver.PhaseInstaller
	}
	prompt := a.buildProtectedPhasePrompt(provider.PluginID, vmInfo, phase, true)
	res, err := a.requestHostConfirmGuarded(ctx, mgr.Broker(), mgr.Registry(), provider.PluginID, prompt, guard)
	if err != nil {
		return nil, err
	}
	if !res.Approved {
		return nil, errors.New("confirmation_denied: user declined auto-install resume")
	}
	return a.resumeAutoInstall(ctx, provider.PluginID, vmInfo.DriverID, vmInfo.Name, guard)
}

// ResumeAutoInstall resumes a paused_for_user or takeover-paused installation.
func (a *App) ResumeAutoInstall(pluginID, driverID, vmName string) (map[string]any, error) {
	return a.resumeAutoInstall(context.Background(), pluginID, driverID, vmName, nil)
}

func (a *App) resumeAutoInstall(ctx context.Context, pluginID, driverID, vmName string, guard *controlResumeGuard) (map[string]any, error) {
	if err := a.verifyControlResumeGuard(guard); err != nil {
		return nil, err
	}
	resumeVM, err := a.autoInstallResumeVMContext(ctx, driverID, vmName)
	if err != nil {
		return nil, err
	}
	if guard != nil {
		if resumeVM.Ref() != guard.vmRef || (guard.vmDir != "" && !dataroot.SamePath(resumeVM.Directory, guard.vmDir)) {
			return nil, control.ErrHostNotReady
		}
		if err := a.verifyControlResumeGuard(guard); err != nil {
			return nil, err
		}
	}
	var (
		mgr      *plugin.Manager
		provider AutoInstallerProviderView
	)
	if guard != nil {
		mgr = guard.mgr
		provider, err = a.resolveAutoInstallerProviderFrom(mgr, pluginID, "")
	} else {
		if strings.TrimSpace(pluginID) == "" {
			pluginID = a.activeAgentSessionPluginID(resumeVM.DriverID, resumeVM.Name)
		}
		mgr, provider, err = a.resolveAutoInstallerProvider(pluginID, guestFamilyForVMInfo(resumeVM))
	}
	if err != nil {
		a.restoreManualInstallGuideFallback(resumeVM.DriverID, resumeVM.Name)
		return nil, err
	}
	driverID, vmName = resumeVM.DriverID, resumeVM.Name
	vmKeyStr := resumeVM.Ref().Key()
	if perr := authorizeAutoInstall(mgr.Broker(), provider.PluginID); perr != nil {
		a.handlePluginPermissionDeniedForVMGuarded(mgr, provider.PluginID, vmKeyStr, vmName, "permission_denied", guard, 0)
		return nil, perr
	}
	hadSession := a.hasActiveAgentSessionOwnedBy(vmKeyStr, provider.PluginID)
	ephemeralToken, err := a.grantEphemeralVMAccessGuarded(provider.PluginID, vmKeyStr, guard)
	if err != nil {
		return nil, err
	}
	var phaseToken uint64
	if !hadSession {
		phase := a.effectiveVMPhase(resumeVM)
		if phase == driver.PhaseNormal {
			phase = driver.PhaseInstaller
		}
		phaseToken, err = a.grantProtectedPhaseGuarded(mgr, provider.PluginID, vmKeyStr, phase, 0, true, guard)
		if err != nil {
			a.revokeEphemeralVMAccessGuarded(provider.PluginID, vmKeyStr, ephemeralToken, guard)
			return nil, err
		}
	}
	if err := a.resumeAgentSessionGuarded(mgr, driverID, vmName, guard); err != nil {
		if !hadSession {
			a.revokeEphemeralVMAccessGuarded(provider.PluginID, vmKeyStr, ephemeralToken, guard)
			a.revokeProtectedPhase(phaseRevocation{mgr: mgr, pluginID: provider.PluginID, vmKey: vmKeyStr, token: phaseToken, guard: guard}, "resume_aborted")
		}
		return nil, err
	}
	callCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var resp map[string]any
	err = mgr.CallSidecar(callCtx, provider.PluginID, "autoinstall/resume", map[string]any{
		"vm": vmKeyStr,
	}, &resp)
	if err != nil {
		if !hadSession {
			a.revokeEphemeralVMAccessGuarded(provider.PluginID, vmKeyStr, ephemeralToken, guard)
			a.revokeProtectedPhase(phaseRevocation{mgr: mgr, pluginID: provider.PluginID, vmKey: vmKeyStr, token: phaseToken, guard: guard}, "resume_failed")
		}
		if a.verifyControlResumeGuard(guard) == nil && !a.hasActiveAgentSession(vmKeyStr) {
			a.restoreManualInstallGuideFallback(driverID, vmName)
		}
		return resp, err
	}
	if err := a.verifyControlResumeGuard(guard); err != nil {
		return nil, err
	}
	// If resuming restarted a runner from a persisted checkpoint (no prior live
	// session in memory), establish the host session with input-lock policy,
	// credential settings, and watcher atomically under sessions.mu -> App.mu
	// so temporary credentials and grants are cleaned up on completion and a
	// stale generation can never mutate or watch a newer generation's session.
	if !hadSession {
		saveUnlock, _ := resp["save_unlock_credential"].(bool)
		stage, _ := resp["stage"].(string)
		secretKey := strings.TrimSpace(provider.SecretSetting)
		if validatePluginSecretSetting(mgr, provider.PluginID, secretKey) != nil {
			secretKey = ""
		}
		session := sessionOptions{
			autoInstall: true, armWatch: true, label: provider.Title, stage: stage,
			secretKey: secretKey, saveUnlock: saveUnlock,
		}
		watchCtx, watchGen, ok, berr := a.beginAgentSessionGuarded(mgr, provider.PluginID, resumeVM, session, guard)
		if berr != nil {
			return nil, berr
		}
		if ok {
			go a.watchAutoInstallSession(watchCtx, watchGen, mgr, provider.PluginID, vmKeyStr, secretKey, !saveUnlock)
		}
	}
	return resp, nil
}

// StopAutoInstall aborts the active auto-install session, revokes authorization,
// and clears the temporary host-protected password setting.
func (a *App) StopAutoInstall(pluginID, driverID, vmName string) error {
	if strings.TrimSpace(pluginID) == "" {
		pluginID = a.activeAgentSessionPluginID(driverID, vmName)
	}
	_ = a.StopAgentSession(driverID, vmName)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	mgr, provider, err := a.resolveAutoInstallerProvider(pluginID, a.autoInstallGuestFamilyForVM(ctx, driverID, vmName))
	if err != nil {
		return err
	}
	vmKeyStr := vmKeyForDriver(driverID, vmName)
	secretSetting := strings.TrimSpace(provider.SecretSetting)
	if validatePluginSecretSetting(mgr, provider.PluginID, secretSetting) == nil {
		err = mgr.SetSecretSetting(provider.PluginID, vmKeyStr, secretSetting, "")
	}
	_ = mgr.CallSidecar(ctx, provider.PluginID, "autoinstall/stop", map[string]any{"vm": vmKeyStr}, nil)
	return err
}

// GetAutoInstallDiagnosticSummary returns a redacted unknown-page/error summary
// safe for the user to copy and share without exposing names, passwords, or images.
func (a *App) GetAutoInstallDiagnosticSummary(pluginID, driverID, vmName string) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if strings.TrimSpace(pluginID) == "" {
		pluginID = a.activeAgentSessionPluginID(driverID, vmName)
	}
	mgr, provider, err := a.resolveAutoInstallerProvider(pluginID, a.autoInstallGuestFamilyForVM(ctx, driverID, vmName))
	if err != nil {
		return nil, err
	}
	var resp map[string]any
	err = mgr.CallSidecar(ctx, provider.PluginID, "autoinstall/diagnosticSummary", map[string]any{
		"vm": vmKeyForDriver(driverID, vmName),
	}, &resp)
	return resp, err
}
