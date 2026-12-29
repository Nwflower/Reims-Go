package uihost

import (
	"fmt"
	"reflect"
	"time"
)

// NonRemoteAppMethods retains the desktop assembly API in the existing Wails
// bindings. A transport must never expose the asset server's http.Handler.
func NonRemoteAppMethods() []string { return []string{"PluginAssetHandler"} }

// RemoteAppMethods is the reviewed allowlist for proxy generation. Return a
// fresh slice so consumers cannot change the contract for other callers.
func RemoteAppMethods() []string {
	return []string{
		"AddVMSharedFolder", "ApplyARMNetwork", "ApplyVMNetwork", "ApplyVMSMBIOS", "ApplyVMSettings",
		"AttachGuestTools", "AttachInstaller", "BrowsePluginMarket", "CanOpenQQGroup", "CancelTask",
		"ChangeVMExtraDevice", "CheckAppUpdate", "CheckDataRoot", "CloneVMCoW", "CompactVMDisk",
		"CompleteSetup", "CopyDiagnosticsFile", "CopyVMScreenshot", "CreateSnapshot", "CreateVM",
		"CreateVMWithDriver", "DeleteCustomThemeScheme", "DeleteInstaller", "DeleteSnapshot",
		"DeleteVM", "DeliverFileToGuest", "DeliverPathsToGuest", "DetachGuestTools", "DisablePlugin",
		"DiscardSuspend", "DownloadARMImage", "DownloadAndAttachOnlineRecovery", "DownloadAppUpdate",
		"DownloadDistributionAssets", "DownloadInstaller", "EjectInstaller", "EnablePlugin",
		"EnterRecovery", "ExportDiagnostics", "FinishInstall", "FocusVMWindow", "ForceQuitApp",
		"GenerateVMSMBIOS", "GetActiveTheme", "GetAutoInstallDiagnosticSummary",
		"GetAutoInstallStatus", "GetCreatePlan", "GetDefenderExclusionCommand", "GetFullscreenHotkey",
		"GetGitHubMirrorConfig", "GetGuestToolsHostDNS", "GetHostDNSConfig", "GetLicenseTexts",
		"GetPluginSettings", "GetPluginUIContributions", "GetStartupState", "GetState",
		"GetStorageBreakdown", "GetTasks", "GetVMActivity", "GetVMAffinity", "GetVMDetail",
		"GetVMDisplay", "GetVMDriveShareSettings", "GetVMEndpointCommand", "GetVMExtraDevices",
		"GetVMInfo", "GetVMNetworkPlan", "GetVMNetworkSettings", "GetVMPluginSettings", "GetVMSMBIOS",
		"GetVMSSHUser", "GetVMSharedFolderSettings", "GetVMStats", "GetVMThumbnail", "GetVMTimezone",
		"GetVMUSB", "InspectPluginArchive", "InstallAppUpdate", "InstallMarketPlugin",
		"InstallMarketPluginVersion", "InstallNpcap", "InstallPluginArchive", "InstallRuntimeArchive",
		"InstallRuntimeOnline", "InvokePluginCommand", "LinkPluginDev", "ListAutoInstallers",
		"ListDistributions", "ListDrivers", "ListInstallers", "ListNetworkAdapters",
		"ListOfflineReleases", "ListPhysicalInstallDisks", "ListPlugins", "ListRemoteRuntimes",
		"ListSnapshots", "MigrateDataRoot", "OpenDataRootFolder", "OpenProcessorScheduling",
		"OpenQQGroup", "OpenSSHTerminal", "OpenSharedFolder", "OpenURL", "OpenVMEndpoint",
		"OpenVMFolder", "OpenVSCodeSSH", "OpenWindowsCoreIsolation", "OpenWindowsSecurityExclusions",
		"OptimizeVMDisk", "PanelBridgeCall", "PauseAgentSession", "PeekPluginMarket", "PickDirectory",
		"PickFile", "PreflightAutoInstall", "PrepareVMProvision", "PreviewCreate", "QuitApp",
		"ReadVMLogs", "RefreshHost", "RemovePlugin", "RemoveRuntime", "RemoveVMSharedFolder",
		"ReopenDataRoot", "RequestClose", "ResizeVMDisk", "ResolveConfirmRequest",
		"ResolveElevationRequest", "RestartVM", "RestoreSnapshot", "ResumeAgentSession",
		"ResumeAutoInstall", "ResumeVM", "RevealARMImage", "RevealDiagnosticsFile",
		"SaveCustomThemeScheme", "ScanInstalledPlugin", "SetActiveTheme", "SetAgentTakeoverPauseSec",
		"SetAppUpdateChannel", "SetAutoPinPCores", "SetDataRoot", "SetDriverOptions",
		"SetEnableHypervisorSwitch", "SetFullscreenHotkey", "SetGitHubMirrorConfig",
		"SetGuestPreventSleep", "SetGuestToolsHostDNS", "SetHostDNSConfig", "SetHypervisorBoot",
		"SetLocale", "SetMinimizeToTray", "SetPluginSettings", "SetQEMUASLR", "SetRuntimeChannel",
		"SetVMAffinity", "SetVMDisplay", "SetVMDriveShareSettings", "SetVMNote", "SetVMSSHUser",
		"SetVMSharedFolderMode", "SetVMTimezone", "SetVMUSB", "StartAutoInstall", "StartVM",
		"StartVMNativeMode", "StopAgentSession", "StopAutoInstall", "StopVM", "SuggestDataRoots",
		"SuggestLanguagePack", "SuspendVM", "SyncApplicationMenu", "TestGitHubMirror", "TestHostDNS",
		"ToggleVMFullscreen", "TypeClipboard", "TypeText", "UpgradeDiskToNVMe", "UseRuntime",
		"ValidateCreate", "ValidateSet", "WriteSSHConfig",
	}
}

// ValidateRemoteBindingSignatures checks the complete method set, including
// promoted methods. The final error is transport status, never a JSON value.
func ValidateRemoteBindingSignatures(app reflect.Type) error {
	if app == nil || app.Kind() != reflect.Pointer || app.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("expected pointer to application struct, got %v", app)
	}
	registered := make(map[string]bool)
	dynamic := make(map[string]bool)
	for _, name := range NonRemoteAppMethods() {
		registered[name] = true
	}
	for _, name := range RemoteAppMethods() {
		if registered[name] {
			return fmt.Errorf("duplicate binding %s", name)
		}
		registered[name] = true
		m, ok := app.MethodByName(name)
		if !ok {
			return fmt.Errorf("missing remote method %s", name)
		}
		if err := validateMethod(m, dynamic); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	for m := range app.Methods() {
		if !registered[m.Name] {
			return fmt.Errorf("unregistered method %s", m.Name)
		}
		delete(registered, m.Name)
	}
	for name := range registered {
		return fmt.Errorf("missing desktop method %s", name)
	}
	if len(dynamic) != 19 {
		return fmt.Errorf("found %d dynamic JSON paths, expected 19: review dynamicJSON", len(dynamic))
	}
	return nil
}

func validateMethod(m reflect.Method, dynamic map[string]bool) error {
	t := m.Type
	n := t.NumOut()
	if n > 0 && t.Out(n-1) == reflect.TypeFor[error]() {
		n--
	}
	if n > 1 || t.IsVariadic() {
		return fmt.Errorf("unsupported signature %s", t)
	}
	check := dtoCheck{visiting: make(map[reflect.Type]bool), dynamic: dynamic}
	for i := 1; i < t.NumIn(); i++ {
		if err := check.validate(t.In(i), fmt.Sprintf("%s.arg%d", m.Name, i)); err != nil {
			return err
		}
	}
	if n == 1 {
		return check.validate(t.Out(0), m.Name+".result")
	}
	return nil
}

// These existing plugin, driver and installer values carry dynamic JSON.
// A proxy must still encode actual values with encoding/json and propagate
// encoding failures. A Go signature alone cannot constrain the contents of any.
func dynamicJSON(path string) bool {
	switch path {
	case "InvokePluginCommand.result", "PanelBridgeCall.result",
		"InvokePluginCommand.arg3{}", "PanelBridgeCall.arg3{}", "SetDriverOptions.arg3{}", "SetPluginSettings.arg3{}",
		"GetPluginSettings.result{}", "GetVMPluginSettings.result{}{}",
		"PreflightAutoInstall.result{}", "StartAutoInstall.result{}", "ResumeAutoInstall.result{}",
		"GetAutoInstallStatus.result{}", "GetAutoInstallDiagnosticSummary.result{}",
		"driver.CreateRequest.Options{}", "driver.VMInfo.DriverData{}",
		"reims.CreatePlan.Options{}", "reims.ValidationIssue.Params{}",
		"plugin.VMTemplateContribution.Defaults{}", "plugin.SettingProperty.Default":
		return true
	}
	return false
}

type dtoCheck struct {
	visiting map[reflect.Type]bool
	dynamic  map[string]bool
}

func (c dtoCheck) validate(t reflect.Type, path string) error {
	if t == reflect.TypeFor[any]() && dynamicJSON(path) {
		c.dynamic[path] = true
		return nil
	}
	if t == reflect.TypeFor[time.Time]() || c.visiting[t] {
		return nil
	}
	c.visiting[t] = true
	defer delete(c.visiting, t)
	switch t.Kind() {
	case reflect.Bool, reflect.String, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return nil
	case reflect.Array, reflect.Slice, reflect.Pointer:
		return c.validate(t.Elem(), path+"[]")
	case reflect.Map:
		if t.Key().Kind() == reflect.String {
			return c.validate(t.Elem(), path+"{}")
		}
	case reflect.Struct:
		visible := false
		for f := range t.Fields() {
			if (!f.IsExported() && !f.Anonymous) || f.Tag.Get("json") == "-" {
				continue
			}
			visible = true
			if err := c.validate(f.Type, t.String()+"."+f.Name); err != nil {
				return err
			}
		}
		if visible || t.NumField() == 0 {
			return nil
		}
	}
	return fmt.Errorf("%s: unsupported JSON type %s", path, t)
}
