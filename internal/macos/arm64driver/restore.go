package arm64driver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

const (
	restoreHelperBinary    = "reims-restore.exe"
	restoreMinFreeLocalGB  = 36.0
	restoreMinFreeRemoteGB = 64.0
)

// errRestoreKeepDir signals that reims-restore may have already completed a
// restore on disk (exited 0 or emitted a done receipt) even though reading or
// parsing its output failed, so createFromIPSW must not delete the VM dir.
var errRestoreKeepDir = errors.New("preserving restored VM directory")

// RestoreReceipt captures the verified identity returned by reims-restore.
type RestoreReceipt struct {
	ECID    string `json:"ecid"`
	Version string `json:"version"`
	Build   string `json:"build"`
}

// EACSOutcome describes the state reported by `reims-restore finish-eacs --json`.
type EACSOutcome struct {
	Status  string `json:"status"` // ready | first_boot_left | boot_again
	Message string `json:"message,omitempty"`
}

type restoreJSONEvent struct {
	Event   string `json:"event"`
	Message string `json:"message,omitempty"`
	What    string `json:"what,omitempty"`
	Done    uint64 `json:"done,omitempty"`
	Total   uint64 `json:"total,omitempty"`
	ECID    string `json:"ecid,omitempty"`
	Version string `json:"version,omitempty"`
	Build   string `json:"build,omitempty"`
}

// ResolveRestoreHelper locates the reims-restore CLI binary via
// REIMS_ARM64_RESTORE_EXE, the installed FyRun runtime, or the default runtime.
func ResolveRestoreHelper(cfg config.Config) (string, error) {
	candidates := []string{strings.TrimSpace(os.Getenv("REIMS_ARM64_RESTORE_EXE"))}
	if inst, err := rt.ResolveForKind(&cfg, rt.FyRunKind); err == nil && inst != nil && inst.Dir != "" {
		candidates = append(candidates, filepath.Join(inst.Dir, "bin", restoreHelperBinary))
	}
	if inst, err := rt.ResolveForKind(&cfg, rt.DefaultKind); err == nil && inst != nil && inst.Dir != "" {
		candidates = append(candidates, filepath.Join(inst.Dir, "bin", restoreHelperBinary))
	}
	for _, p := range candidates {
		if p == "" {
			continue
		}
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Size() > 0 {
			return p, nil
		}
	}
	return "", errors.New("missing reims-restore helper for ARM64 IPSW restore (bundle bin/reims-restore.exe in the FyRun runtime or set REIMS_ARM64_RESTORE_EXE)")
}

// ResolveAssetsDir locates ARM64 Ambrosia graphics assets (ReimsGraphics.elf +
// ARM64e kexts) when bundled with the runtime or configured via REIMS_ARM64_ASSETS_DIR.
func ResolveAssetsDir(cfg config.Config) string {
	candidates := []string{strings.TrimSpace(os.Getenv("REIMS_ARM64_ASSETS_DIR"))}
	if inst, err := rt.ResolveForKind(&cfg, rt.FyRunKind); err == nil && inst != nil && inst.Dir != "" {
		candidates = append(candidates, filepath.Join(inst.Dir, "share", "arm64"))
	}
	if inst, err := rt.ResolveForKind(&cfg, rt.DefaultKind); err == nil && inst != nil && inst.Dir != "" {
		candidates = append(candidates, filepath.Join(inst.Dir, "share", "arm64"))
	}
	for _, dir := range candidates {
		if dir == "" {
			continue
		}
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			return dir
		}
	}
	return ""
}

func isIPSWCreateRequest(opts map[string]any) bool {
	if opts == nil {
		return false
	}
	ipsw, _ := opts["restore_ipsw"].(string)
	ver, _ := opts["macos_version"].(string)
	disk, _ := opts["disk"].(string)
	return strings.TrimSpace(ipsw) != "" || (strings.TrimSpace(disk) == "" && strings.TrimSpace(ver) != "")
}

func validateIPSWCreate(cfg config.Config, opts map[string]any) []driver.ValidationIssue {
	var issues []driver.ValidationIssue
	ipswPath, _ := opts["restore_ipsw"].(string)
	ipswPath = strings.TrimSpace(ipswPath)
	ver, _ := opts["macos_version"].(string)
	ver = strings.TrimSpace(ver)

	for _, manual := range []string{"disk", "aux"} {
		if s, _ := opts[manual].(string); strings.TrimSpace(s) != "" {
			issues = append(issues, driver.ValidationIssue{
				Field:   manual,
				Message: "IPSW restore creates a fresh system disk and AUX image; omit manual disk/aux paths",
			})
		}
	}
	if ipswPath != "" {
		if !strings.EqualFold(filepath.Ext(ipswPath), ".ipsw") {
			issues = append(issues, driver.ValidationIssue{Field: "restore_ipsw", Message: "select a macOS .ipsw file"})
		} else if info, err := os.Stat(ipswPath); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			issues = append(issues, driver.ValidationIssue{Field: "restore_ipsw", Message: "selected IPSW is not a readable regular file"})
		} else if manifest, err := installer.InspectIPSWManifest(ipswPath); err != nil {
			issues = append(issues, driver.ValidationIssue{Field: "restore_ipsw", Message: err.Error()})
		} else if !manifest.HasVMA2 {
			issues = append(issues, driver.ValidationIssue{Field: "restore_ipsw", Message: "selected IPSW does not support Apple Silicon VirtualMac2,1"})
		}
	}
	if ver != "" && ipswPath == "" {
		if _, err := installer.PickARM64RestoreRelease(installer.CuratedARM64RestoreReleases, ver); err != nil && !strings.EqualFold(ver, "latest") {
			issues = append(issues, driver.ValidationIssue{Field: "macos_version", Message: err.Error()})
		}
	}
	diskGiB := defaultDiskGiB
	if parsed, err := parseDiskGiB(opts["disk_size"]); err != nil {
		issues = append(issues, driver.ValidationIssue{Field: "disk_size", Message: err.Error()})
	} else if parsed > 0 {
		diskGiB = parsed
	}
	if diskGiB < minDiskGiB || diskGiB > maxDiskGiB {
		issues = append(issues, driver.ValidationIssue{
			Field:   "disk_size",
			Message: fmt.Sprintf("ARM64 macOS disk size must be between %dG and %dG", minDiskGiB, maxDiskGiB),
		})
	}
	if cfg.DataRoot != "" {
		needGB := 0.0
		if ipswPath == "" {
			needGB = restoreMinFreeRemoteGB
		} else if info, err := os.Stat(ipswPath); err == nil && info.Size() >= 1<<30 {
			needGB = restoreMinFreeLocalGB
		}
		if needGB > 0 {
			if freeGB := host.Inspect(cfg.DataRoot).FreeDiskGB; freeGB > 0 && freeGB < needGB {
				issues = append(issues, driver.ValidationIssue{
					Field:   "disk_size",
					Message: fmt.Errorf("ARM64 IPSW restore needs at least %.0f GB free space (%.1f GB available)", needGB, freeGB).Error(),
				})
			}
		}
	}
	if _, err := ResolveRestoreHelper(cfg); err != nil {
		issues = append(issues, driver.ValidationIssue{Field: "restore_ipsw", Message: err.Error()})
	}
	return issues
}

func (d *Driver) createFromIPSW(ctx context.Context, req driver.CreateRequest, stdout, stderr io.Writer) error {
	cfg := d.cfg()
	helperExe, err := ResolveRestoreHelper(cfg)
	if err != nil {
		return err
	}
	p, _ := profileFromCreateOptions(req.Name, req.Options)
	diskGiB := defaultDiskGiB
	if parsed, err := parseDiskGiB(req.Options["disk_size"]); err == nil && parsed > 0 {
		diskGiB = parsed
	}

	ipswPath, _ := req.Options["restore_ipsw"].(string)
	ipswPath = strings.TrimSpace(ipswPath)
	if ipswPath == "" {
		ver, _ := req.Options["macos_version"].(string)
		ipswPath, err = d.downloadRestoreIPSW(ctx, cfg, ver, stdout)
		if err != nil {
			return err
		}
	} else {
		ipswPath, err = filepath.Abs(ipswPath)
		if err != nil {
			return err
		}
	}

	firmwarePath, _ := req.Options["firmware"].(string)
	firmwarePath = strings.TrimSpace(firmwarePath)
	if firmwarePath == "" {
		if stdout != nil {
			_, _ = fmt.Fprintf(stdout, "Ensuring Ambrosia %s boot firmware...\n", AmbrosiaVersion)
		}
		firmwarePath, err = EnsureAmbrosiaFirmware(ctx, cfg.XDGCacheDir())
		if err != nil {
			return err
		}
	}

	dir, err := d.vmDir(req.Name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	succeeded := false
	keepDir := false
	defer func() {
		if !succeeded && !keepDir {
			_ = os.RemoveAll(dir)
		}
	}()

	ecidOpt, _ := req.Options["ecid"].(string)
	receipt, err := runRestoreHelper(ctx, helperExe, ipswPath, dir, diskGiB, strings.TrimSpace(ecidOpt), stdout, stderr)
	if err != nil {
		keepDir = errors.Is(err, errRestoreKeepDir)
		return err
	}
	ecidNorm, err := fyrun.ValidateArm64ECID(receipt.ECID)
	if err != nil {
		return fmt.Errorf("restore helper returned invalid ECID: %w", err)
	}

	baseCfg, fullCfg, err := AssembleAmbrosiaBundles(dir, ResolveAssetsDir(cfg))
	if err != nil {
		return err
	}
	if p.MACAddress == "" && p.Network {
		mac, err := generateMAC()
		if err != nil {
			return err
		}
		p.MACAddress = mac
	}

	p.Disk = "disk.img"
	p.Aux = "aux.img.trimmed"
	p.Firmware = firmwarePath
	p.ECID = ecidNorm
	p.Version = receipt.Version
	baseRel := filepath.Base(baseCfg)
	fullRel := ""
	if fullCfg != "" {
		fullRel = filepath.Base(fullCfg)
	}
	if HasEACSFirstBoot(dir) {
		if stdout != nil {
			_, _ = fmt.Fprintln(stdout, "Saving a temporary sparse copy for first-boot recovery")
		}
		if err := saveFirstBootDisk(ctx, dir); err != nil {
			if ctx.Err() != nil {
				return err
			}
			// The copy only helps if the first boot is cut short. The restore
			// itself succeeded, so keep it.
			if stdout != nil {
				_, _ = fmt.Fprintf(stdout, "Warning: continuing without it: %v\n", err)
			}
		}
		p.ConfigBlob = baseRel + ambrosiaConfigLoad
		p.InstallState = &InstallState{
			Stage:      driver.InstallStageRestorePending,
			Version:    receipt.Version,
			Build:      receipt.Build,
			NeedsEACS:  true,
			BaseConfig: baseRel,
			FullConfig: fullRel,
			StartedAt:  time.Now().UTC().Format(time.RFC3339Nano),
		}
	} else {
		if fullRel != "" {
			p.ConfigBlob = fullRel + ambrosiaConfigLoad
		} else {
			p.ConfigBlob = baseRel + ambrosiaConfigLoad
		}
	}

	if err := writeProfile(dir, p); err != nil {
		return err
	}
	if err := driver.WriteOwnerDriver(dir, DriverID); err != nil {
		return err
	}
	succeeded = true
	return nil
}

func (d *Driver) downloadRestoreIPSW(ctx context.Context, cfg config.Config, want string, stdout io.Writer) (string, error) {
	releases, err := installer.ListARM64RestoreReleases(ctx)
	if err != nil && len(releases) == 0 {
		return "", err
	}
	rel, err := installer.PickARM64RestoreRelease(releases, want)
	if err != nil {
		return "", err
	}
	cache := installer.RestoreCache{Dir: installer.RestoreDir(&cfg)}
	res, err := cache.Download(ctx, rel, func(u installer.Update) {
		if stdout == nil {
			return
		}
		switch u.Kind {
		case installer.KindStep, installer.KindNote:
			if u.Message != "" {
				_, _ = fmt.Fprintln(stdout, u.Message)
			}
		case installer.KindProgress:
			if u.Total > 0 {
				_, _ = fmt.Fprintf(stdout, "IPSW download: %d%% of %.1f MB\n", int(u.Percent), float64(u.Total)/1e6)
			}
		}
	})
	if err != nil {
		return "", err
	}
	return res.Image, nil
}

func runRestoreHelper(ctx context.Context, helperExe, ipswPath, vmDir string, diskGiB int, ecid string, stdout, stderr io.Writer) (RestoreReceipt, error) {
	args := []string{
		"restore",
		"--ipsw", ipswPath,
		"--dir", windowsVerbatimDir(vmDir),
		"--disk-gib", strconv.Itoa(diskGiB),
		"--json",
	}
	if ecid != "" {
		args = append(args, "--ecid", ecid)
	}
	cmd := exec.CommandContext(ctx, helperExe, args...)
	host.HideConsole(cmd)
	cmd.Dir = vmDir
	if stderr != nil {
		cmd.Stderr = stderr
	}
	outPipe, err := cmd.StdoutPipe()
	if err != nil {
		return RestoreReceipt{}, err
	}
	if err := cmd.Start(); err != nil {
		return RestoreReceipt{}, fmt.Errorf("start reims-restore: %w", err)
	}

	var receipt RestoreReceipt
	var gotReceipt bool
	sc := bufio.NewScanner(outPipe)
	sc.Buffer(make([]byte, 4096), 256*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev restoreJSONEvent
		if json.Unmarshal([]byte(line), &ev) != nil {
			if stdout != nil {
				_, _ = fmt.Fprintln(stdout, line)
			}
			continue
		}
		switch ev.Event {
		case "step", "note":
			if stdout != nil && ev.Message != "" {
				_, _ = fmt.Fprintln(stdout, ev.Message)
			}
		case "progress":
			if stdout != nil && ev.Total > 0 {
				pct := ev.Done * 100 / ev.Total
				_, _ = fmt.Fprintf(stdout, "%s: %d%% of %.1f MB\n", ev.What, pct, float64(ev.Total)/1e6)
			}
		case "done":
			receipt = RestoreReceipt{ECID: ev.ECID, Version: ev.Version, Build: ev.Build}
			gotReceipt = true
		}
	}
	scanErr := sc.Err()
	if scanErr != nil {
		// Drain remaining stdout so the child never blocks on a full pipe before exit.
		_, _ = io.Copy(io.Discard, outPipe)
	}
	waitErr := cmd.Wait()
	// A canceled helper is killed, so its exit status says nothing useful.
	if ctx.Err() != nil && waitErr != nil {
		err := ctx.Err()
		if gotReceipt {
			err = errors.Join(errRestoreKeepDir, err)
		}
		return RestoreReceipt{}, err
	}
	if scanErr != nil {
		err := fmt.Errorf("read reims-restore output: %w", scanErr)
		if waitErr != nil {
			err = errors.Join(err, fmt.Errorf("reims-restore exited: %w", waitErr))
		}
		if waitErr == nil || gotReceipt {
			err = errors.Join(errRestoreKeepDir, err)
		}
		return RestoreReceipt{}, err
	}
	if waitErr != nil {
		err := fmt.Errorf("reims-restore failed: %w", waitErr)
		if gotReceipt {
			err = errors.Join(errRestoreKeepDir, err)
		}
		return RestoreReceipt{}, err
	}
	if !gotReceipt {
		return RestoreReceipt{}, errors.Join(errRestoreKeepDir, errors.New("reims-restore exited without returning a restore receipt"))
	}
	return receipt, nil
}

func runFinishEACS(ctx context.Context, helperExe, vmDir string) (EACSOutcome, error) {
	cmd := exec.CommandContext(ctx, helperExe, "finish-eacs", "--dir", windowsVerbatimDir(vmDir), "--json")
	host.HideConsole(cmd)
	cmd.Dir = vmDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		if strings.Contains(string(out), "first boot was cut short before it made its Data volume") && strings.Contains(string(out), "holds no copy of the restored disk") {
			err = errors.Join(err, errInterruptedFirstBoot)
		}
		return EACSOutcome{}, fmt.Errorf("reims-restore finish-eacs failed: %s: %w", strings.TrimSpace(string(out)), err)
	}
	var outcome EACSOutcome
	if err := json.Unmarshal(bytesTrimSpace(out), &outcome); err != nil {
		return EACSOutcome{}, fmt.Errorf("decode finish-eacs output: %w", err)
	}
	if outcome.Status != "ready" && outcome.Status != "first_boot_left" && outcome.Status != "boot_again" {
		return EACSOutcome{}, fmt.Errorf("unexpected finish-eacs status %q", outcome.Status)
	}
	return outcome, nil
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}
