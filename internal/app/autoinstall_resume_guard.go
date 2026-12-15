package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/control"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func (a *App) validateAutoInstallTarget(vm driver.VMInfo) error {
	if host.IsWindowsRawDevicePath(vm.DiskPath) || host.IsWindowsRawDevicePath(vm.DiskSummary) {
		return i18n.NewCodedError(a.locale(), "E_AUTOINSTALL_RAW_DISK", "physical_disk.autoinstall", nil, nil)
	}
	return a.validateAutoInstallDriver(vm.DriverID)
}

// validateAutoInstallDriver verifies that driverID can drive unattended
// installation via console/QMP capabilities (with Stambha fallback before init).
func (a *App) validateAutoInstallDriver(driverID string) error {
	canon := driver.CanonicalDriverID(strings.TrimSpace(driverID))
	if canon == driver.BuiltinStambhaDriverID {
		return errors.New("automatic installation is unavailable for Stambha VMs")
	}
	if canon == "" || canon == driver.BuiltinReimsMacOSDriverID {
		return nil
	}
	a.mu.Lock()
	router := a.driverRouter
	a.mu.Unlock()
	if router != nil {
		if drv, err := router.DriverByID(canon); err == nil {
			caps := drv.Capabilities()
			if len(caps) > 0 &&
				!driver.HasCapability(caps, driver.CapQMP) &&
				!driver.HasCapability(caps, driver.CapConsole) &&
				!driver.HasCapability(caps, driver.CapUnattended) {
				return fmt.Errorf("automatic installation is unavailable for driver %q", canon)
			}
		}
	}
	return nil
}

func isOfflineInstallerPath(path string) bool {
	lower := strings.ToLower(strings.TrimSpace(path))
	return strings.Contains(lower, "offline-installer") && !strings.HasSuffix(lower, ".dmg")
}

// validateAutoInstallInstallerRequirement enforces provider.RequiresOfflineInstaller
// before granting permissions, storing secrets, or launching the state machine.
func validateAutoInstallInstallerRequirement(provider AutoInstallerProviderView, vm driver.VMInfo) error {
	if !provider.RequiresOfflineInstaller {
		return nil
	}
	if !vmInfoBool(vm, "has_installer") || !isOfflineInstallerPath(vmInfoString(vm, "installer_path")) {
		return errors.New("auto-install requires an official Reims-Go offline installer image (*-offline-installer.img); local DMG or online recovery media must be installed manually in macOS Recovery")
	}
	return nil
}

func (a *App) enforceAutoInstallStartRequirements(provider AutoInstallerProviderView, vm driver.VMInfo, guard *controlResumeGuard) error {
	if err := validateAutoInstallInstallerRequirement(provider, vm); err != nil {
		if vm.State == "running" && a.verifyControlResumeGuard(guard) == nil {
			a.restoreManualInstallGuideFallback(vm.DriverID, vm.Name)
		}
		return err
	}
	return nil
}

// autoInstallGuestFamily resolves the guest family for driverID (defaulting to
// "macos" for built-in macOS drivers and unspecified legacy calls).
func (a *App) autoInstallGuestFamily(driverID string) string {
	canon := strings.ToLower(driver.CanonicalDriverID(strings.TrimSpace(driverID)))
	if canon == "" || canon == driver.BuiltinReimsMacOSDriverID || strings.Contains(canon, "macos") || strings.Contains(canon, "apple") {
		return "macos"
	}
	return ""
}

// guestFamilyForVMInfo resolves a VM's guest OS family with the same precedence
// as StartAutoInstall: explicit vm.GuestOS.Family first, then driver inference.
func (a *App) guestFamilyForVMInfo(vm driver.VMInfo) string {
	if vm.GuestOS != nil && strings.TrimSpace(vm.GuestOS.Family) != "" {
		return strings.TrimSpace(vm.GuestOS.Family)
	}
	return a.autoInstallGuestFamily(vm.DriverID)
}

// autoInstallGuestFamilyForVM resolves the guest family for driverID+vmName by
// inspecting the VM's metadata first and falling back to driver inference.
func (a *App) autoInstallGuestFamilyForVM(ctx context.Context, driverID, vmName string) string {
	if strings.TrimSpace(vmName) != "" {
		if vm, err := a.resolveVMInfoContext(ctx, driverID, vmName); err == nil {
			return a.guestFamilyForVMInfo(vm)
		}
	}
	return a.autoInstallGuestFamily(driverID)
}

// activeAgentSessionPluginID returns the plugin ID currently owning an active
// agent session for driverID+vmName, or "" when no session is active.
func (a *App) activeAgentSessionPluginID(driverID, vmName string) string {
	if strings.TrimSpace(vmName) == "" {
		return ""
	}
	key := vmKeyForDriver(driverID, vmName)
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	if sess := a.sessions.active[key]; sess != nil {
		return strings.TrimSpace(sess.pluginID)
	}
	return ""
}

func validatePluginSecretSetting(mgr *plugin.Manager, pluginID, settingKey string) error {
	settingKey = strings.TrimSpace(settingKey)
	if settingKey == "" {
		return fmt.Errorf("auto-installer plugin %q does not declare a secret_setting for password storage", pluginID)
	}
	if mgr == nil || mgr.Registry() == nil {
		return errors.New("plugin manager is unavailable")
	}
	info, ok := mgr.Registry().Info(pluginID)
	if !ok {
		return fmt.Errorf("auto-installer plugin %q is not registered", pluginID)
	}
	if info.Settings == nil {
		return fmt.Errorf("auto-installer plugin %q does not declare secret setting %q in its manifest", pluginID, settingKey)
	}
	prop, exists := info.Settings.Properties[settingKey]
	if !exists || !prop.Secret {
		return fmt.Errorf("auto-installer plugin %q setting %q is not declared as secret", pluginID, settingKey)
	}
	return nil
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

type phaseGrantKey struct {
	pluginID string
	vmKey    string
}

type protectedPhaseGrant struct {
	token          uint64
	controlGen     uint64
	pluginID       string
	vmKey          string
	phase          string
	grantedAt      time.Time
	expiresAt      time.Time
	untilPhaseExit bool
	denied         bool
}

func (g protectedPhaseGrant) isActive(now time.Time) bool {
	if g.denied {
		return false
	}
	if g.untilPhaseExit {
		return true
	}
	return !g.expiresAt.IsZero() && now.Before(g.expiresAt)
}

func (g protectedPhaseGrant) isDeniedActive(now time.Time) bool {
	if !g.denied {
		return false
	}
	return g.expiresAt.IsZero() || now.Before(g.expiresAt)
}

// controlResumeGuard pins an externally requested (named-pipe) or asynchronous
// host confirmation operation to the exact plugin manager, control generation,
// data-root generation, control session, and VM identity active when admitted.
type controlResumeGuard struct {
	mgr          *plugin.Manager
	controlGen   uint64
	dataRootGen  uint64
	session      string
	sessionGen   uint64
	sessionGenOK bool
	vmRef        driver.VMRef
	vmDir        string
}

// capturePluginGenGuard snapshots the active plugin manager and host
// generations so asynchronous confirmation dialogs cannot commit grants or
// denials after a plugin or data-root reload.
func (a *App) capturePluginGenGuard(mgr *plugin.Manager) *controlResumeGuard {
	a.mu.Lock()
	defer a.mu.Unlock()
	if mgr == nil {
		mgr = a.pluginMgr
	}
	if mgr == nil {
		return nil
	}
	return &controlResumeGuard{
		mgr:         mgr,
		controlGen:  a.shell.controlGen,
		dataRootGen: a.shell.dataRootGen,
	}
}

func (a *App) verifyControlResumeGuardLocked(guard *controlResumeGuard) error {
	if guard == nil {
		return nil
	}
	if a.shell.shuttingDown {
		return control.ErrHostShuttingDown
	}
	if a.shell.pluginsReloading || a.shell.migratingData {
		return control.ErrHostNotReady
	}
	if a.pluginMgr == nil || a.pluginMgr != guard.mgr || a.shell.controlGen != guard.controlGen || a.shell.dataRootGen != guard.dataRootGen {
		return control.ErrHostNotReady
	}
	if guard.sessionGenOK {
		if guard.sessionGen != a.shell.controlGen {
			return control.ErrHostNotReady
		}
	} else if guard.session != "" && a.shell.controlServer != nil {
		if boundGen, ok := a.shell.controlServer.SessionGeneration(guard.session); !ok || boundGen != guard.controlGen {
			return control.ErrHostNotReady
		}
	}
	return nil
}

func (a *App) verifyControlResumeGuard(guard *controlResumeGuard) error {
	if guard == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.verifyControlResumeGuardLocked(guard)
}

// withControlGuardLocked runs fn directly when guard is nil, or verifies guard
// under App.mu before running fn while App.mu remains held. Callers that
// already hold sessions.mu and/or confirm.mu preserve the global lock order
// (sessions.mu -> confirm.mu -> App.mu).
func (a *App) withControlGuardLocked(guard *controlResumeGuard, fn func()) error {
	if guard == nil {
		fn()
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.verifyControlResumeGuardLocked(guard); err != nil {
		return err
	}
	fn()
	return nil
}

// grantEphemeralVMAccessGuarded atomically verifies guard, writes a
// generation-pinned ephemeral VM access grant, and updates any active session
// owned by pluginID on vmKey inside the same sessions.mu -> App.mu critical
// section so re-issuing a grant never leaves the session holding a stale token.
func (a *App) grantEphemeralVMAccessGuarded(pluginID, vmKey string, guard *controlResumeGuard) (uint64, error) {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	a.mu.Lock()
	if guard != nil {
		if gerr := a.verifyControlResumeGuardLocked(guard); gerr != nil {
			a.mu.Unlock()
			return 0, gerr
		}
	}
	token := a.writeEphemeralVMAccessLocked(pluginID, vmKey, a.shell.controlGen)
	a.mu.Unlock()
	return token, nil
}

func (a *App) writeEphemeralVMAccessLocked(pluginID, vmKey string, controlGen uint64) uint64 {
	if a.sessions.ephemeralVMAccess == nil {
		a.sessions.ephemeralVMAccess = map[string]map[string]ephemeralAccessGrant{}
	}
	if a.sessions.ephemeralVMAccess[pluginID] == nil {
		a.sessions.ephemeralVMAccess[pluginID] = map[string]ephemeralAccessGrant{}
	}
	a.sessions.ephemeralSeq++
	token := a.sessions.ephemeralSeq
	a.sessions.ephemeralVMAccess[pluginID][vmKey] = ephemeralAccessGrant{
		token:      token,
		controlGen: controlGen,
	}
	if sess := a.sessions.active[vmKey]; sess != nil && sess.pluginID == pluginID {
		sess.ephemeralGrant = true
		sess.ephemeralToken = token
	}
	return token
}

// revokeEphemeralVMAccessGuarded cleans up an ephemeral grant. When token != 0,
// deletion matches only that globally unique token even if a reload advanced
// generations (so orphaned pre-session records are always removed without ever
// touching a newer generation's grant). When token == 0 and guard != nil,
// deletion is gated atomically on guard under sessions.mu -> App.mu.
func (a *App) revokeEphemeralVMAccessGuarded(pluginID, vmKey string, token uint64, guard *controlResumeGuard) {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	var effectiveGuard *controlResumeGuard
	if token == 0 {
		effectiveGuard = guard
	}
	_ = a.withControlGuardLocked(effectiveGuard, func() {
		a.deleteEphemeralVMAccessTokenLocked(pluginID, vmKey, token)
	})
}

func (a *App) deleteEphemeralVMAccessTokenLocked(pluginID, vmKey string, token uint64) {
	m := a.sessions.ephemeralVMAccess[pluginID]
	if m == nil {
		return
	}
	cur, ok := m[vmKey]
	if !ok || (token != 0 && cur.token != token) {
		return
	}
	delete(m, vmKey)
	if len(m) == 0 {
		delete(a.sessions.ephemeralVMAccess, pluginID)
	}
}

// grantProtectedPhaseGuarded atomically verifies guard, records a
// generation-pinned protected-phase grant, and syncs any active session's
// phaseToken inside a single sessions.mu -> confirm.mu -> App.mu critical
// section so re-issuing phase authorization never leaves an active session
// holding a stale token.
func (a *App) grantProtectedPhaseGuarded(pinnedMgr *plugin.Manager, pluginID, vmKey, phase string, durationMinutes int, untilPhaseExit bool, guard *controlResumeGuard) (uint64, error) {
	if phase == "" {
		phase = driver.PhaseInstaller
	}
	now := time.Now()
	grant := protectedPhaseGrant{
		pluginID:       pluginID,
		vmKey:          vmKey,
		phase:          phase,
		grantedAt:      now,
		untilPhaseExit: untilPhaseExit,
	}
	if !untilPhaseExit {
		grant.expiresAt = now.Add(normalizeGrantDuration(durationMinutes))
	}
	var broker *plugin.Broker
	if pinnedMgr != nil {
		broker = pinnedMgr.Broker()
	}
	key := phaseGrantKey{pluginID: pluginID, vmKey: vmKey}
	a.sessions.mu.Lock()
	a.confirm.mu.Lock()
	a.mu.Lock()
	if guard != nil {
		if gerr := a.verifyControlResumeGuardLocked(guard); gerr != nil {
			a.mu.Unlock()
			a.confirm.mu.Unlock()
			a.sessions.mu.Unlock()
			return 0, gerr
		}
	} else if broker == nil && a.pluginMgr != nil {
		broker = a.pluginMgr.Broker()
	}
	a.confirm.grantSeq++
	grant.token = a.confirm.grantSeq
	grant.controlGen = a.shell.controlGen
	if a.confirm.protectedPhaseGrants == nil {
		a.confirm.protectedPhaseGrants = map[phaseGrantKey]protectedPhaseGrant{}
	}
	a.confirm.protectedPhaseGrants[key] = grant
	if sess := a.sessions.active[vmKey]; sess != nil && sess.pluginID == pluginID {
		sess.phaseToken = grant.token
	}
	a.mu.Unlock()
	a.confirm.mu.Unlock()
	a.sessions.mu.Unlock()
	if broker != nil {
		scope := fmt.Sprintf("%s:%dm", phase, durationMinutes)
		if untilPhaseExit {
			scope = phase + ":until_phase_exit"
		}
		broker.Audit(pluginID, "PHASE_AUTH_GRANTED", vmKey+" "+scope)
	}
	a.refreshAgentSessionVisuals(vmKey)
	return grant.token, nil
}

// recordProtectedPhaseGrantGuarded atomically commits an approved protected-
// phase grant and updates any owning active session's phaseToken under
// sessions.mu -> confirm.mu -> App.mu. Returns false without mutating state if
// guard has become stale due to a reload or shutdown.
func (a *App) recordProtectedPhaseGrantGuarded(broker *plugin.Broker, pluginID, vmKey, phase string, durationMinutes int, untilPhaseExit bool, guard *controlResumeGuard) bool {
	now := time.Now()
	grant := protectedPhaseGrant{
		pluginID:       pluginID,
		vmKey:          vmKey,
		phase:          phase,
		grantedAt:      now,
		untilPhaseExit: untilPhaseExit,
	}
	if !untilPhaseExit {
		grant.expiresAt = now.Add(normalizeGrantDuration(durationMinutes))
	}
	key := phaseGrantKey{pluginID: pluginID, vmKey: vmKey}
	a.sessions.mu.Lock()
	a.confirm.mu.Lock()
	a.mu.Lock()
	if guard != nil && a.verifyControlResumeGuardLocked(guard) != nil {
		a.mu.Unlock()
		a.confirm.mu.Unlock()
		a.sessions.mu.Unlock()
		return false
	}
	a.confirm.grantSeq++
	grant.token = a.confirm.grantSeq
	grant.controlGen = a.shell.controlGen
	if a.confirm.protectedPhaseGrants == nil {
		a.confirm.protectedPhaseGrants = map[phaseGrantKey]protectedPhaseGrant{}
	}
	a.confirm.protectedPhaseGrants[key] = grant
	if sess := a.sessions.active[vmKey]; sess != nil && sess.pluginID == pluginID {
		sess.phaseToken = grant.token
	}
	a.mu.Unlock()
	a.confirm.mu.Unlock()
	a.sessions.mu.Unlock()
	if broker != nil {
		scope := fmt.Sprintf("%s:%dm", phase, durationMinutes)
		if untilPhaseExit {
			scope = phase + ":until_phase_exit"
		}
		broker.Audit(pluginID, "PHASE_AUTH_GRANTED", vmKey+" "+scope)
	}
	a.refreshAgentSessionVisuals(vmKey)
	return true
}

// recordProtectedPhaseDenialGuarded atomically verifies guard, writes the
// denial cooldown record, and detaches any owning active session (plus its
// ephemeral access token) inside a single sessions.mu -> confirm.mu -> App.mu
// critical section so a stale denial can never terminate a new generation's
// session after a reload.
func (a *App) recordProtectedPhaseDenialGuarded(mgr *plugin.Manager, broker *plugin.Broker, pluginID, vmKey, vmName, phase string, guard *controlResumeGuard) bool {
	now := time.Now()
	normKey, driverID, normName, reason := normalizeDeniedVMTarget(vmKey, vmName, "confirmation_denied")
	key := phaseGrantKey{pluginID: pluginID, vmKey: normKey}
	var (
		sess           *agentSession
		otherActive    bool
		otherCompleted bool
		ov             interface{ Remove(string) }
	)
	a.sessions.mu.Lock()
	a.confirm.mu.Lock()
	a.mu.Lock()
	if guard != nil && a.verifyControlResumeGuardLocked(guard) != nil {
		a.mu.Unlock()
		a.confirm.mu.Unlock()
		a.sessions.mu.Unlock()
		return false
	}
	if mgr == nil && guard == nil {
		mgr = a.pluginMgr
	}
	curGen := a.shell.controlGen
	a.confirm.grantSeq++
	if a.confirm.protectedPhaseGrants == nil {
		a.confirm.protectedPhaseGrants = map[phaseGrantKey]protectedPhaseGrant{}
	}
	a.confirm.protectedPhaseGrants[key] = protectedPhaseGrant{
		token:      a.confirm.grantSeq,
		controlGen: curGen,
		pluginID:   pluginID,
		vmKey:      normKey,
		phase:      phase,
		grantedAt:  now,
		expiresAt:  now.Add(protectedPhaseDenialCooldown),
		denied:     true,
	}
	sess, otherActive, otherCompleted, ov = a.detachDeniedSessionLocked(pluginID, normKey)
	a.mu.Unlock()
	a.confirm.mu.Unlock()
	a.sessions.mu.Unlock()
	if broker != nil {
		broker.Audit(pluginID, "PHASE_AUTH_DENIED", normKey+" "+phase)
	}
	// Denial record already replaced any approved grant on key, so do not
	// revoke it while finalizing the already-detached session.
	a.finalizePermissionDeniedSession(mgr, sess, ov, normKey, driverID, normName, reason, otherActive, otherCompleted, false, guard)
	return true
}

// revokeProtectedPhaseGuarded revokes a protected-phase grant. When token != 0,
// deletion matches only that globally unique token even if a reload advanced
// generations, so orphaned grants are cleaned up without touching a newer
// generation's grant. When token == 0 and guard != nil, deletion is gated
// atomically on guard under confirm.mu -> App.mu.
func (a *App) revokeProtectedPhaseGuarded(pinnedMgr *plugin.Manager, pluginID, vmKey, reason string, token uint64, guard *controlResumeGuard) {
	key := phaseGrantKey{pluginID: pluginID, vmKey: vmKey}
	var broker *plugin.Broker
	if pinnedMgr != nil {
		broker = pinnedMgr.Broker()
	}
	revoked := false
	a.confirm.mu.Lock()
	var effectiveGuard *controlResumeGuard
	if token == 0 {
		effectiveGuard = guard
	}
	_ = a.withControlGuardLocked(effectiveGuard, func() {
		if broker == nil && guard == nil {
			a.mu.Lock()
			if a.pluginMgr != nil {
				broker = a.pluginMgr.Broker()
			}
			a.mu.Unlock()
		}
		if g, ok := a.confirm.protectedPhaseGrants[key]; ok && (token == 0 || g.token == token) {
			delete(a.confirm.protectedPhaseGrants, key)
			revoked = !g.denied
		}
	})
	a.confirm.mu.Unlock()
	if revoked && broker != nil {
		broker.Audit(pluginID, "PHASE_AUTH_REVOKED", vmKey+" "+reason)
	}
}

func (a *App) revokeProtectedPhaseForVMGuarded(pinnedMgr *plugin.Manager, vmKey, reason string, guard *controlResumeGuard) {
	var broker *plugin.Broker
	if pinnedMgr != nil {
		broker = pinnedMgr.Broker()
	}
	var revoked []protectedPhaseGrant
	a.confirm.mu.Lock()
	err := a.withControlGuardLocked(guard, func() {
		if broker == nil && guard == nil {
			a.mu.Lock()
			if a.pluginMgr != nil {
				broker = a.pluginMgr.Broker()
			}
			a.mu.Unlock()
		}
		for k, g := range a.confirm.protectedPhaseGrants {
			if k.vmKey == vmKey {
				revoked = append(revoked, g)
				delete(a.confirm.protectedPhaseGrants, k)
			}
		}
		for k := range a.confirm.protectedPhaseInFlight {
			if k.vmKey == vmKey {
				delete(a.confirm.protectedPhaseInFlight, k)
			}
		}
	})
	a.confirm.mu.Unlock()
	if err != nil {
		return
	}
	if broker != nil {
		for _, g := range revoked {
			if !g.denied {
				broker.Audit(g.pluginID, "PHASE_AUTH_REVOKED", vmKey+" "+reason)
			}
		}
	}
}
