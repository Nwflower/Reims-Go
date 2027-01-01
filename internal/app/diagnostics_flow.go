package app

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/app/diagnostics"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
)

type DiagnosticsExportResult diagnostics.Result

func usesFyRunConsole(vm driver.VMInfo) bool {
	endpoint, _ := vm.DriverData["console_endpoint"].(string)
	return strings.HasPrefix(endpoint, "fyrun://") || strings.HasPrefix(endpoint, `\\.\pipe\reims-fyrun-`) ||
		strings.HasSuffix(endpoint, "/fyrun.sock") || liveFyRunPID(vm.Directory) > 0
}

func vmLogFiles(vm driver.VMInfo) diagnostics.Logs {
	return diagnostics.LogFiles(vm, vm.Ref().DriverID == driver.BuiltinReimsMacOSDriverID && liveFyRunPID(vm.Directory) > 0)
}

// ExportDiagnostics collects a redacted troubleshooting zip bundle through the owning driver.
func (a *App) ExportDiagnostics(driverID, name string) (DiagnosticsExportResult, error) {
	if err := a.requireWritableDataRoot(); err != nil {
		return DiagnosticsExportResult{}, err
	}
	var vm driver.VMInfo
	var err error
	if strings.TrimSpace(name) != "" {
		vm, err = a.GetVMInfo(driverID, name)
		if err != nil {
			return DiagnosticsExportResult{}, err
		}
	}
	cfgCopy := a.runtimeConfig()
	a.mu.Lock()
	appLogs := append([]string(nil), a.obs.recentLogs...)
	root := a.root
	a.mu.Unlock()
	snapshot := a.inspectHost(&cfgCopy, root)
	rep, active := snapshot.Host, snapshot.ActiveRuntime
	bundle := diagnostics.Bundle{}
	logs := vmLogFiles(vm)
	bundle.FyRun = logs.FyRun
	if logs.FyRun || (vm.Name == "" && fyRunMacOSHost() && snapshot.FyRun.Runtime != nil) {
		active = snapshot.FyRun.Runtime
	}
	label := "host"
	pluginKey := ""
	var info *driver.VMInfo
	if vm.Name != "" {
		info = &vm
		label = vm.Name
		ref := vm.Ref()
		pluginKey = ref.Key()
		if ref.DriverID != driver.BuiltinReimsMacOSDriverID {
			label = sshHostAlias(ref.DriverID, vm.Name)
		}
		if vm.DriverData["serial_log"] != false {
			bundle.SerialLog, bundle.SerialTruncated = a.readDiagnosticsLog(vm, logs, true)
		}
		bundle.QEMULog, bundle.QEMUTruncated = a.readDiagnosticsLog(vm, logs, false)
	}
	bundle.HostReport, bundle.Optimizations, bundle.Runtime, bundle.AppLogs = rep, a.evaluateOptimizations(rep), active, appLogs
	bundle.VMInfo, bundle.PluginDiagnostics = info, a.collectPluginDiagnostics(context.Background(), pluginKey)
	reportsDir, err := filepath.Abs(filepath.Join(cfgCopy.DataRoot, "reports"))
	if err != nil {
		return DiagnosticsExportResult{}, err
	}
	result, err := diagnostics.WriteZip(reportsDir, label, time.Now(), bundle)
	if err != nil {
		return DiagnosticsExportResult{}, err
	}
	a.emitLog(label, "Diagnostics exported: "+result.Path)
	return DiagnosticsExportResult(result), nil
}

func (a *App) readDiagnosticsLog(vm driver.VMInfo, logs diagnostics.Logs, serial bool) (string, bool) {
	ref := vm.Ref()
	if ref.DriverID != driver.BuiltinReimsMacOSDriverID || vm.Directory == "" {
		log, err := a.ReadVMLogs(ref.DriverID, ref.Name, serial)
		if err != nil {
			return "", false
		}
		return log, false
	}
	return logs.Read(vm.Directory, serial)
}

func (a *App) RevealDiagnosticsFile(path string) error {
	resolved, err := diagnostics.ResolveZipPath(a.currentDataRoot(), path)
	if err != nil {
		return err
	}
	return host.RevealFile(resolved)
}

func (a *App) CopyDiagnosticsFile(path string) error {
	resolved, err := diagnostics.ResolveZipPath(a.currentDataRoot(), path)
	if err != nil {
		return err
	}
	return host.CopyFileToClipboard(resolved)
}
