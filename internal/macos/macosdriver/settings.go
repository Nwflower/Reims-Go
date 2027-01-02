package macosdriver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

func autoResolutionAfterSet(cur reims.VMDetail, opts reims.SetOpts) bool {
	if !vmstart.SupportsAutoResolution(cmp.Or(opts.Graphics, cur.Graphics)) {
		return false
	}
	if opts.AutoResolution != nil {
		return *opts.AutoResolution
	}
	return cur.AutoResolution && vmstart.SupportsAutoResolution(cur.Graphics) && strings.TrimSpace(opts.Resolution) == ""
}

type SettingsState struct {
	CPUs, Displays                                                              int
	Memory, Resolution, GPU, DiskController, DiskCache, AudioBackend, GuestLang string
	AutoResolution, LockAspectRatio, Borderless, NestedVirt, Audio              bool
}

type SettingsOutcome struct {
	Valid, Running bool
	Before, After  SettingsState
}

type settingsOutcomeKey struct{}

func WithSettingsOutcome(ctx context.Context, outcome *SettingsOutcome) context.Context {
	return context.WithValue(ctx, settingsOutcomeKey{}, outcome)
}

func configuredResolution(cur reims.VMDetail) string {
	if raw, ok := reims.ReadConfiguredResolution(cur.Directory); ok {
		return raw
	}
	return cur.Resolution
}

func needsAutoResolutionSync(cur reims.VMDetail, configured, resolution string) bool {
	return !vmstart.SupportsAutoResolution(cur.Graphics) || !strings.EqualFold(strings.TrimSpace(configured), resolution)
}

// ApplyVMOptions saves the settings batch while the caller holds the VM operation lock.
func ApplyVMOptions(ctx context.Context, c *reims.Client, cur reims.VMDetail, opts reims.SetOpts, stdout, stderr io.Writer, applyGuestLang func(reims.VMDetail) error) (err error) {
	return saveOptions(ctx, cur, opts, c.DisplayFixedMode, applyGuestLang, func(o reims.SetOpts) error { return c.Set(ctx, o, stdout, stderr) })
}

func saveOptions(ctx context.Context, cur reims.VMDetail, opts reims.SetOpts, fixed bool, applyGuestLang func(reims.VMDetail) error, save func(reims.SetOpts) error) (err error) {
	live := cur.State == "running" || cur.State == "paused"
	prevDisplay := vmstart.ReadVMDisplay(cur.Directory)
	cur.AutoResolution = prevDisplay.AutoResolution
	cur.LockAspectRatio = prevDisplay.LockAspectRatio
	nextDisplay := prevDisplay
	nextDisplay.AutoResolution = autoResolutionAfterSet(cur, opts)
	if !vmstart.SupportsAspectLock(cmp.Or(opts.Graphics, cur.Graphics)) {
		nextDisplay.LockAspectRatio = false
	} else if opts.LockAspectRatio != nil {
		nextDisplay.LockAspectRatio = *opts.LockAspectRatio
	}
	cur.Resolution = configuredResolution(cur)
	syncAutoResolution := nextDisplay.AutoResolution && opts.AutoResolution != nil
	if syncAutoResolution {
		opts.Resolution = ""
		if !live {
			borderless := cur.Borderless
			if opts.Borderless != nil {
				borderless = *opts.Borderless
			}
			target, _ := vmstart.ResolveTargetDisplay(prevDisplay, host.ConnectedDisplays())
			resolution, _ := host.RecommendAutoResolution(target, borderless, fixed)
			if needsAutoResolutionSync(cur, cur.Resolution, resolution) {
				opts.Resolution = resolution
			}
		}
	}
	outcome, _ := ctx.Value(settingsOutcomeKey{}).(*SettingsOutcome)
	if strings.TrimSpace(opts.GuestLang) != "" {
		cur.GuestLang = opencore.ReadSavedGuestLang(cur.Directory)
		if cur.GuestLang == "" {
			if path := opencore.ResolveOpenCorePath(cur.Directory); path != "" {
				cur.GuestLang, _ = opencore.ReadImagePrevLang(path)
			}
		}
	}
	ctlCommitted := false
	if nextDisplay != prevDisplay {
		var saveErr error
		if nextDisplay.AutoResolution == prevDisplay.AutoResolution {
			_, saveErr = vmstart.SaveVMLockAspectRatio(cur.Directory, nextDisplay.LockAspectRatio)
		} else {
			_, saveErr = vmstart.SaveVMDisplay(cur.Directory, nextDisplay)
		}
		if saveErr != nil {
			return saveErr
		}
		defer func() {
			if err != nil && !ctlCommitted {
				if _, rollbackErr := vmstart.SaveVMDisplay(cur.Directory, prevDisplay); rollbackErr != nil {
					err = errors.Join(err, rollbackErr)
				}
			}
		}()
	}
	if opts.NestedVirt != nil {
		prevNestedVirt, readErr := vmstart.ReadVMNestedVirt(cur.Directory)
		if readErr != nil {
			return readErr
		}
		cur.NestedVirt = prevNestedVirt.Enabled
		if err := vmstart.SaveVMNestedVirt(cur.Directory, vmstart.VMNestedVirtConfig{Enabled: *opts.NestedVirt}); err != nil {
			return err
		}
		defer func() {
			if err != nil && !ctlCommitted {
				if rollbackErr := vmstart.SaveVMNestedVirt(cur.Directory, prevNestedVirt); rollbackErr != nil {
					err = errors.Join(err, rollbackErr)
				}
			}
		}()
	}
	guestLangAfterSet := !live && opts.Graphics != "" && opts.Graphics != cur.Graphics
	if !guestLangAfterSet {
		if err := applyGuestLang(cur); err != nil {
			return err
		}
	}
	if reims.HasCtlSetChanges(opts) {
		if err := save(opts); err != nil {
			return err
		}
		ctlCommitted = true
	}
	if guestLangAfterSet {
		if err := applyGuestLang(cur); err != nil {
			if outcome != nil {
				*outcome = settingsOutcome(cur, opts, nextDisplay, live)
			}
			return err
		}
	}
	if outcome != nil {
		*outcome = settingsOutcome(cur, opts, nextDisplay, live)
	}
	return nil
}

func settingsOutcome(cur reims.VMDetail, applied reims.SetOpts, display vmstart.VMDisplayConfig, live bool) SettingsOutcome {
	before := SettingsState{
		CPUs: cur.CPUs, Displays: cur.Displays, Memory: cur.Memory, Resolution: cur.Resolution,
		GPU: cur.GPU, DiskController: cur.DiskController, DiskCache: cmp.Or(cur.DiskCache, "default"),
		AudioBackend: cmp.Or(cur.AudioBackend, "auto"), GuestLang: cmp.Or(cur.GuestLang, "en-US:0"),
		AutoResolution:  vmstart.SupportsAutoResolution(cur.Graphics) && cur.AutoResolution,
		LockAspectRatio: vmstart.SupportsAspectLock(cur.Graphics) && cur.LockAspectRatio,
		Borderless:      cur.Borderless, NestedVirt: cur.NestedVirt, Audio: cur.Audio,
	}
	after := before
	after.AutoResolution = display.AutoResolution
	after.LockAspectRatio = display.LockAspectRatio
	after.Memory = cmp.Or(applied.Memory, before.Memory)
	after.GPU = cmp.Or(applied.GPU, before.GPU)
	if dc := strings.ToLower(strings.TrimSpace(applied.DiskController)); dc != "" {
		after.DiskController = dc
	}
	if dcache := strings.ToLower(strings.TrimSpace(applied.DiskCache)); dcache != "" {
		after.DiskCache = dcache
	}
	after.AudioBackend = cmp.Or(applied.AudioBackend, before.AudioBackend)
	if applied.Resolution != "" {
		after.Resolution = applied.Resolution
		if raw, found := reims.ReadConfiguredResolution(cur.Directory); found {
			after.Resolution = raw
		}
	}
	if applied.CPUs > 0 {
		after.CPUs = applied.CPUs
	}
	if applied.Displays > 0 {
		after.Displays = applied.Displays
	}
	if applied.Borderless != nil {
		after.Borderless = *applied.Borderless
	}
	if applied.NestedVirt != nil {
		after.NestedVirt = *applied.NestedVirt
	}
	if applied.Audio != nil {
		after.Audio = *applied.Audio
	}
	if strings.TrimSpace(applied.GuestLang) != "" {
		after.GuestLang = cmp.Or(opencore.ReadSavedGuestLang(cur.Directory), before.GuestLang)
	}
	return SettingsOutcome{Valid: true, Running: live, Before: before, After: after}
}

func (d *ReimsMacOSDriver) guard() startprep.MutationGuard {
	cfg := d.getConfig()
	return startprep.MutationGuard{Locale: cfg.Locale, FyRun: fyrun.Manager{Config: &cfg}}
}

func (d *ReimsMacOSDriver) checkFyMutable(dir, name string) error {
	if err := d.guard().Check(dir, name, "changing the VM"); err != nil {
		return err
	}
	mgr := d.guard().FyRun
	if err := mgr.CheckStopped(dir); err != nil {
		return err
	}
	state, err := mgr.InspectSuspendState(dir)
	if err != nil {
		return err
	}
	if state != nil {
		return fmt.Errorf("resume or discard the FyRun suspend state for %s before making changes", name)
	}
	return nil
}

// lockFyVM rechecks registration under the operation lock. A delete or
// relocation may have won the race after the initial directory lookup.
func (d *ReimsMacOSDriver) lockFyVM(ctx context.Context, name string, mutable bool) (reims.VMDetail, func(), error) {
	var empty reims.VMDetail
	if err := ctx.Err(); err != nil {
		return empty, nil, err
	}
	dir, err := d.vmDir(name)
	if err != nil {
		return empty, nil, err
	}
	release, err := reims.LockVMDirectory(dir)
	if err != nil {
		return empty, nil, err
	}
	if current, e := d.vmDir(name); e != nil || dir != current {
		release()
		return empty, nil, fmt.Errorf("VM %q registration changed", name)
	}
	if mutable {
		if err := d.checkFyMutable(dir, name); err != nil {
			release()
			return empty, nil, err
		}
	}
	det, _, err := d.fyDetail(name, dir)
	if err != nil {
		release()
		return empty, nil, err
	}
	return det, release, nil
}

func fyString(v any) string { s, _ := v.(string); return s }
func fyInt(v any) int       { i, _ := v.(int64); return int(i) }

func fyConfigDetail(name, dir string, c registry.VMConfig) (reims.VMDetail, error) {
	if !filepath.IsAbs(dir) || c["name"] != name || c["profile"] != "q35-x86_64" || c.Table("q35") == nil {
		return reims.VMDetail{}, fmt.Errorf("expected registered Q35 macOS VM %q in %s", name, dir)
	}
	q, display, network, audio := c.Table("q35"), c.Table("display"), c.Table("network"), c.Table("audio")
	var args []string
	tokens, _ := c["extra_args"].([]any)
	for _, v := range tokens {
		args = append(args, fyString(v))
	}
	media := fyString(q["installer"])
	memory := fyInt(c["memory_mib"])
	periph := ReadFyRunPeripherals(c, dir)
	det := reims.VMDetail{Name: name, Directory: dir, Kind: fyString(c["profile"]), State: "stopped", CPUs: fyInt(c["cpus"]), Memory: fmt.Sprintf("%dM", memory),
		Disk: fyString(c["disk"]), DiskController: configuredStorageBus(c), DiskCache: fyString(q["disk_cache"]),
		Graphics: cmp.Or(fyString(c["graphics"]), "reims-vgpu"), GPU: fyString(c.Table("gpu")["select"]),
		Displays: max(1, fyInt(display["count"])), Resolution: fyString(display["resolution"]), Borderless: display["borderless"] == true, Capture: display["capture"] == true,
		HasOpenCore: fyString(q["opencore"]) != "", HasInstaller: media != "", InstallerPath: resolveVMFilePath(dir, media),
		Audio: audio["enabled"] == true, AudioBackend: fyString(audio["backend"]), Trackpad: periph.Trackpad, Wireless: periph.Wireless,
		Network: network["enabled"] == true, SSHPort: fyInt(network["ssh_port"]),
		StopTimeout: fyInt(c["stop_timeout_secs"]), ExtraArgs: reims.JoinShellArgs(args), GuestLang: opencore.ReadSavedGuestLang(dir),
		Logs: c["logs"] == true || c.Table("logs")["enabled"] == true, LogLevel: cmp.Or(fyString(c["log_level"]), fyString(c.Table("logs")["level"]))}
	if memory%1024 == 0 {
		det.Memory = fmt.Sprintf("%dG", memory/1024)
	}
	rec, err := reims.ReadNetworkRecord(dir)
	if err != nil {
		return det, err
	}
	det.NetworkMode = reims.EffectiveNetworkMode(det.Network, det.ExtraArgs, rec)
	det.GuestToolsAttached = reims.HasGuestToolsArgs(det.ExtraArgs)
	nested, err := vmstart.ReadVMNestedVirt(dir)
	det.NestedVirt, det.NestedVirtInvalid = nested.Enabled, err != nil
	return det, nil
}

func (d *ReimsMacOSDriver) fyDetail(name, dir string) (reims.VMDetail, *fyrun.RuntimeState, error) {
	doc, err := registry.ReadFyRunConfig(dir)
	if err != nil {
		return reims.VMDetail{}, nil, err
	}
	det, err := fyConfigDetail(name, dir, doc)
	if err != nil {
		return det, nil, err
	}
	guard := d.guard()
	st, err := guard.Inspect(dir)
	if err != nil {
		return det, nil, err
	}
	switch {
	case st.FyRunRunning:
		det.State, det.Headless = "running", st.FyRunState.Headless
		return det, &st.FyRunState, nil
	case st.LegacyQEMURunning:
		det.State = "running"
		return det, &fyrun.RuntimeState{PID: st.LegacyQEMUPID}, nil
	case st.Suspended():
		det.State = "suspended"
	default:
		info, err := guard.FyRun.InspectSuspendState(dir)
		if err != nil {
			det.State = "suspended"
		} else if info != nil {
			det.State = "suspended"
			det.SuspendInfo = &reims.SuspendInfo{CreatedAt: info.CreatedAt, VMStateSize: info.VMStateSize}
		}
	}
	return det, nil, nil
}

func (d *ReimsMacOSDriver) fyInfo(name, dir string, active rt.Installed) (driver.VMInfo, error) {
	det, live, err := d.fyDetail(name, dir)
	if err != nil {
		return driver.VMInfo{}, err
	}
	info, err := d.detailInfo(det, active, live)
	if live != nil {
		info.PID = &live.PID
	}
	return info, err
}

// Registry writers acquire the registry and VM locks in that order. Check
// inside the callback instead of holding a non-reentrant VM lock on entry.
func (d *ReimsMacOSDriver) updateFyConfig(ctx context.Context, name string, change func(registry.VMConfig, reims.VMDetail) error) error {
	dir, err := d.vmDir(name)
	if err != nil {
		return err
	}
	if err = d.checkFyMutable(dir, name); err != nil {
		return err
	}
	return d.store().UpdateFyRunConfig(ctx, dir, func(doc registry.VMConfig) error {
		if current, err := d.vmDir(name); err != nil || current != dir {
			return errors.New("VM registration changed")
		}
		if err := d.checkFyMutable(dir, name); err != nil {
			return err
		}
		cur, err := fyConfigDetail(name, dir, doc)
		if err != nil {
			return err
		}
		return change(doc, cur)
	})
}

func (d *ReimsMacOSDriver) setFyRun(ctx context.Context, req driver.SetRequest) error {
	var opts reims.SetOpts
	if err := decodeMap(req.Changes, &opts); err != nil {
		return err
	}
	opts.Name = req.Name
	return d.updateFyConfig(ctx, req.Name, func(doc registry.VMConfig, cur reims.VMDetail) error {
		if opts.DiskController != "" && opts.DiskController != "nvme" {
			return errors.New("FyRun requires NVMe storage")
		}
		if opts.CPUs > 64 || opts.CPUs < 0 {
			return errors.New("FyRun requires 1–64 CPUs")
		}
		if opts.Memory != "" {
			if gb, ok := reims.ParseSizeGB(opts.Memory); !ok || gb < 2 || gb > 65536 {
				return errors.New("invalid FyRun memory size")
			}
		}
		return saveOptions(ctx, cur, opts, false, func(cur reims.VMDetail) error {
			if opts.GuestLang == "" {
				return nil
			}
			return opencore.WriteSavedGuestLang(cur.Directory, opts.GuestLang)
		}, func(o reims.SetOpts) error { return applyFySettings(doc, o) })
	})
}

func fyTable(doc registry.VMConfig, key string) map[string]any {
	table := doc.Table(key)
	if table == nil {
		table = map[string]any{}
		doc[key] = table
	}
	return table
}

func applyFySettings(doc registry.VMConfig, o reims.SetOpts) error {
	if o.CPUs > 0 {
		doc["cpus"] = int64(o.CPUs)
	}
	if o.Memory != "" {
		gb, ok := reims.ParseSizeGB(o.Memory)
		if !ok || gb < 2 || gb > 65536 {
			return errors.New("invalid FyRun memory size")
		}
		doc["memory_mib"] = int64(gb * 1024)
	}
	if strings.EqualFold(strings.TrimSpace(o.GPU), "auto") {
		delete(doc.Table("gpu"), "select")
		o.GPU = ""
	}
	if o.Displays > 0 {
		fyTable(doc, "display")["count"] = int64(o.Displays)
	}
	for _, field := range []struct{ table, key, value string }{
		{"q35", "disk_controller", o.DiskController}, {"q35", "disk_cache", o.DiskCache}, {"audio", "backend", o.AudioBackend}, {"display", "resolution", o.Resolution}, {"gpu", "select", o.GPU},
	} {
		if field.value != "" {
			fyTable(doc, field.table)[field.key] = field.value
		}
	}
	for _, field := range []struct {
		table, key string
		value      *bool
	}{
		{"display", "borderless", o.Borderless}, {"display", "capture", o.Capture}, {"audio", "enabled", o.Audio}, {"input", "trackpad", o.Trackpad}, {"network", "enabled", o.Network},
	} {
		if field.value != nil {
			fyTable(doc, field.table)[field.key] = *field.value
		}
	}
	if o.Wireless != nil {
		if wireless := doc.Table("wireless"); wireless != nil {
			wireless["enabled"] = *o.Wireless
		} else {
			doc["wireless"] = *o.Wireless
		}
	}
	if o.StopTimeout != nil {
		doc["stop_timeout_secs"] = int64(*o.StopTimeout)
	}
	if o.SSHPort != nil {
		fyTable(doc, "network")["ssh_port"] = int64(*o.SSHPort)
	}
	if o.Logs != nil || o.LogLevel != "" {
		logs := registry.NormalizeLogs(doc)
		if o.Logs != nil {
			logs["enabled"] = *o.Logs
		}
		if o.LogLevel != "" {
			logs["level"] = o.LogLevel
		}
	}
	if o.Graphics != "" {
		doc["graphics"] = o.Graphics
	}
	if o.ExtraArgs != nil {
		args, err := reims.ShellArgs(*o.ExtraArgs)
		if err != nil {
			return err
		}
		doc["extra_args"] = args
	}
	for _, pair := range o.Env {
		k, v, ok := strings.Cut(pair, "=")
		if !ok || k == "" {
			return errors.New("expected environment entry KEY=VALUE")
		}
		fyTable(doc, "extra_env")[k] = v
	}
	return nil
}

func mergeFyRunEnv(doc registry.VMConfig, gpuSelect string, rep host.Report, base []string) []string {
	out := append([]string(nil), base...)
	if extra := doc.Table("extra_env"); len(extra) > 0 {
		keys := make([]string, 0, len(extra))
		for k := range extra {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			if v, ok := extra[k].(string); ok && strings.TrimSpace(k) != "" && !hasEnvKey(out, k) {
				out = append(out, k+"="+v)
			}
		}
	}
	if !hasEnvKey(out, "VK_DRIVER_FILES") {
		if icd := resolveFyGPUDriverFile(doc, gpuSelect, rep); icd != "" {
			out = append(out, "VK_DRIVER_FILES="+icd)
		}
	}
	return out
}

func appendFyRunWindowEnv(env []string, vmDir string, displays []host.DisplayInfo, borderless bool, resolution string, headless bool) []string {
	if headless {
		return env
	}
	setDefault := func(k, v string) {
		if !hasEnvKey(env, k) {
			env = append(env, k+"="+v)
		}
	}
	if borderless {
		setDefault("REIMS_VGPU_WINDOW_BORDERLESS", "1")
	}
	if vmstart.UsesFixedGuestMode(vmDir, displays, borderless, resolution) {
		setDefault("REIMS_VGPU_WINDOW_FIXED_MODE", "1")
	}
	if vmstart.ReadVMDisplay(vmDir).LockAspectRatio {
		setDefault(vmstart.WindowAspectLockEnv, "1")
	}
	return env
}

func hasEnvKey(env []string, name string) bool {
	prefix := strings.ToLower(name) + "="
	for _, kv := range env {
		if strings.HasPrefix(strings.ToLower(kv), prefix) {
			return true
		}
	}
	return false
}

func resolveFyGPUDriverFile(doc registry.VMConfig, gpuSelect string, rep host.Report) string {
	sel := strings.TrimSpace(gpuSelect)
	if sel == "" || strings.EqualFold(sel, "auto") {
		if rep.RecommendedGPU != nil && rep.RecommendedGPU.VulkanICD != "" {
			return rep.RecommendedGPU.VulkanICD
		}
		return strings.TrimSpace(fyString(doc.Table("gpu")["driver_file"]))
	}
	for _, g := range rep.GPUs {
		if g.VulkanICD == "" {
			continue
		}
		if strings.EqualFold(g.VulkanICD, sel) || strings.EqualFold(g.Name, sel) || strings.EqualFold(string(g.Kind), sel) {
			return g.VulkanICD
		}
	}
	return strings.TrimSpace(fyString(doc.Table("gpu")["driver_file"]))
}
