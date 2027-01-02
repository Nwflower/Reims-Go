package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	vmsvc "github.com/Nwflower/reims-go/internal/service/vm"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

func suspendVM(ctx context.Context, cfg *config.Config, driverID, name string) error {
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return err
	}
	defer closeService()
	_, vm, err := svc.Resolve(ctx, driverID, name)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Suspending %s...\n", vm.Name)
	res, err := svc.Suspend(ctx, vm.Ref(), nil, os.Stdout, os.Stderr)
	if err != nil {
		return err
	}
	fmt.Printf("Suspended %s (%.2f GiB saved)\n", vm.Name, float64(res.VMStateSize)/float64(1<<30))
	return nil
}

func resumeVM(ctx context.Context, cfg *config.Config, driverID, name string, viaWindow, headless bool) error {
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return err
	}
	defer closeService()
	_, vm, err := svc.Resolve(ctx, driverID, name)
	if err != nil {
		return err
	}
	ref := vm.Ref()
	if viaWindow && windowHandoffWorks {
		return runInWindow(ctx, cfg, ref.DriverID, ref.Name, true, headless)
	}
	if err := requireDirectNetwork(vm); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Resuming %s...\n", ref.Name)
	startAt := time.Now()
	resumeCtx := ctx
	if headless {
		resumeCtx = vmstart.WithHeadless(resumeCtx)
	}
	if _, err := svc.Resume(resumeCtx, ref, nil, os.Stdout, os.Stderr); err != nil {
		return err
	}
	rep := host.Inspect(cfg.DataRoot)
	if line := vmsvc.ApplyResumedAffinity(ctx, svc, cfg, rep, ref, vm); line != "" {
		fmt.Fprintln(os.Stderr, line)
	}
	fmt.Printf("Resumed %s in %.1fs\n", ref.Name, time.Since(startAt).Seconds())
	return nil
}

func discardSuspendVM(ctx context.Context, cfg *config.Config, driverID, name string) error {
	svc, closeService, err := openCLILifecycle(cfg)
	if err != nil {
		return err
	}
	defer closeService()
	if err := svc.DiscardSuspend(ctx, driver.VMRef{DriverID: driverID, Name: name}); err != nil {
		return err
	}
	fmt.Printf("Discarded suspend state for %s\n", name)
	return nil
}

const vmMigrateUsage = "usage: reims-go vm migrate [--check] [--discard-legacy-suspend] [--upgrade-nvme] [--rollback] [--json] <name>"

type vmMigrateFlags struct {
	Name                 string
	Check                bool
	DiscardLegacySuspend bool
	UpgradeNVMe          bool
	Rollback             bool
	JSON                 bool
}

type vmMigrateBlocker struct {
	Code            string   `json:"code"`
	Message         string   `json:"message"`
	Acknowledgeable bool     `json:"acknowledgeable,omitempty"`
	Choices         []string `json:"choices,omitempty"`
}

type vmMigrateDisk struct {
	Path             string   `json:"path"`
	Format           string   `json:"format,omitempty"`
	Compatible       bool     `json:"compatible"`
	Valid            bool     `json:"valid"`
	IncompatibleZstd bool     `json:"incompatible_zstd,omitempty"`
	BackingFile      string   `json:"backing_file,omitempty"`
	SnapshotCount    uint64   `json:"snapshot_count,omitempty"`
	Errors           []string `json:"errors,omitempty"`
}

type vmMigrateOpenCore struct {
	Path           string   `json:"path,omitempty"`
	BackupPath     string   `json:"backup_path,omitempty"`
	BackupExists   bool     `json:"backup_exists,omitempty"`
	State          string   `json:"state"`
	Classification string   `json:"classification,omitempty"`
	Ready          bool     `json:"ready"`
	CanAutoUpgrade bool     `json:"can_auto_upgrade"`
	CustomReasons  []string `json:"custom_reasons,omitempty"`
	Issues         []string `json:"issues,omitempty"`
}

type vmMigrateReport struct {
	VMName               string             `json:"vm_name"`
	VMDir                string             `json:"vm_dir"`
	Mode                 string             `json:"mode"`
	Ready                bool               `json:"ready"`
	CanMigrate           bool               `json:"can_migrate"`
	Migrated             bool               `json:"migrated,omitempty"`
	RolledBack           bool               `json:"rolled_back,omitempty"`
	PostCheckError       string             `json:"post_check_error,omitempty"`
	Blockers             []vmMigrateBlocker `json:"blockers,omitempty"`
	Actions              []string           `json:"actions,omitempty"`
	FyRunRunning         bool               `json:"fyrun_running,omitempty"`
	ActiveQEMUPID        int                `json:"active_qemu_pid,omitempty"`
	LegacySuspend        bool               `json:"legacy_suspend,omitempty"`
	LegacySuspendFormats []string           `json:"legacy_suspend_formats,omitempty"`
	MidInstallSATA       bool               `json:"mid_install_sata,omitempty"`
	StorageBus           string             `json:"storage_bus,omitempty"`
	NeedsStorageBusNVMe  bool               `json:"needs_storage_bus_nvme,omitempty"`
	Disk                 vmMigrateDisk      `json:"disk"`
	OpenCore             vmMigrateOpenCore  `json:"opencore"`
}

type vmMigrateBackend interface {
	ResolveVMDir(name string) (string, error)
	Preflight(ctx context.Context, vmDir string) (vmMigrateReport, error)
	Migrate(ctx context.Context, vmDir string, discardLegacySuspend, upgradeNVMe bool) error
	Rollback(ctx context.Context, vmDir string) error
}

func parseVMMigrateArgs(args []string) (vmMigrateFlags, error) {
	fs := flag.NewFlagSet("vm migrate", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var opts vmMigrateFlags
	fs.BoolVar(&opts.Check, "check", false, "Run read-only FyRun migration preflight checks without modifying VM files")
	fs.BoolVar(&opts.DiscardLegacySuspend, "discard-legacy-suspend", false, "Explicitly discard legacy QEMU suspend state before cold-booting under FyRun")
	fs.BoolVar(&opts.UpgradeNVMe, "upgrade-nvme", false, "Explicitly switch a safe non-installing SATA/AHCI disk controller to NVMe")
	fs.BoolVar(&opts.Rollback, "rollback", false, "Restore opencore.pre-fyrun.qcow2 backup back to opencore.qcow2")
	fs.BoolVar(&opts.JSON, "json", false, "Output structured JSON")

	vmName := ""
	parseArgs := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		vmName = strings.TrimSpace(args[0])
		parseArgs = args[1:]
	}
	if err := fs.Parse(parseArgs); err != nil {
		return vmMigrateFlags{}, err
	}
	if vmName == "" {
		if fs.NArg() != 1 {
			return vmMigrateFlags{}, errors.New(vmMigrateUsage)
		}
		vmName = strings.TrimSpace(fs.Arg(0))
	} else if fs.NArg() > 0 {
		return vmMigrateFlags{}, errors.New(vmMigrateUsage)
	}
	if vmName == "" {
		return vmMigrateFlags{}, errors.New(vmMigrateUsage)
	}
	opts.Name = vmName
	if opts.Check && opts.Rollback {
		return vmMigrateFlags{}, errors.New("--check and --rollback cannot be combined")
	}
	if opts.Check && (opts.DiscardLegacySuspend || opts.UpgradeNVMe) {
		return vmMigrateFlags{}, errors.New("--check is read-only and cannot be combined with --discard-legacy-suspend or --upgrade-nvme")
	}
	if opts.Rollback && (opts.DiscardLegacySuspend || opts.UpgradeNVMe) {
		return vmMigrateFlags{}, errors.New("--rollback cannot be combined with --discard-legacy-suspend or --upgrade-nvme")
	}
	return opts, nil
}

func vmMigrateQuery(args []string) bool {
	opts, err := parseVMMigrateArgs(args)
	return err == nil && opts.Check
}

func cmdVMMigrate(ctx context.Context, cfg *config.Config, loc i18n.Locale, args []string) error {
	opts, err := parseVMMigrateArgs(args)
	if err != nil {
		return err
	}
	if err := requireCLIMacOSEnabled(cfg, loc); err != nil {
		return err
	}
	backend, err := newMacOSFyRunMigrateBackend(cfg, !opts.Rollback)
	if err != nil {
		return err
	}
	return runVMMigrate(ctx, loc, opts, backend, os.Stdout)
}

func runVMMigrate(ctx context.Context, loc i18n.Locale, opts vmMigrateFlags, backend vmMigrateBackend, out io.Writer) error {
	vmDir, err := backend.ResolveVMDir(opts.Name)
	if err != nil {
		return err
	}
	switch {
	case opts.Check:
		rep, err := backend.Preflight(ctx, vmDir)
		if err != nil {
			return err
		}
		rep.VMName = opts.Name
		rep.Mode = "check"
		return writeVMMigrateOutput(out, loc, opts.JSON, rep)
	case opts.Rollback:
		if err := backend.Rollback(ctx, vmDir); err != nil {
			return err
		}
		backupPath := filepath.Join(vmDir, openCorePreFyRunBackupName)
		backupSt, statErr := os.Stat(backupPath)
		backupExists := statErr == nil && backupSt.Mode().IsRegular() && backupSt.Size() > 0
		rep := vmMigrateReport{
			VMName:     opts.Name,
			VMDir:      vmDir,
			Mode:       "rollback",
			RolledBack: true,
			OpenCore: vmMigrateOpenCore{
				BackupPath:   backupPath,
				BackupExists: backupExists,
			},
		}
		return writeVMMigrateOutput(out, loc, opts.JSON, rep)
	default:
		if err := backend.Migrate(ctx, vmDir, opts.DiscardLegacySuspend, opts.UpgradeNVMe); err != nil {
			return err
		}
		rep, err := backend.Preflight(ctx, vmDir)
		if err != nil {
			rep = vmMigrateReport{VMDir: vmDir, PostCheckError: err.Error()}
		}
		rep.VMName = opts.Name
		rep.Mode = "migrate"
		rep.Migrated = true
		return writeVMMigrateOutput(out, loc, opts.JSON, rep)
	}
}

func writeVMMigrateOutput(w io.Writer, loc i18n.Locale, asJSON bool, rep vmMigrateReport) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	writeVMMigrateReport(w, loc, rep)
	return nil
}

func writeVMMigrateReport(w io.Writer, loc i18n.Locale, r vmMigrateReport) {
	zh := loc == i18n.ZhCN
	if r.Mode == "rollback" {
		if r.OpenCore.BackupExists {
			if zh {
				fmt.Fprintf(w, "已回滚虚拟机 %s 的 OpenCore 镜像（备份保留于 %s）\n", r.VMName, r.OpenCore.BackupPath)
			} else {
				fmt.Fprintf(w, "Rolled back OpenCore image for VM %s (backup preserved at %s)\n", r.VMName, r.OpenCore.BackupPath)
			}
		} else {
			if zh {
				fmt.Fprintf(w, "已回滚虚拟机 %s 的 OpenCore 镜像\n", r.VMName)
			} else {
				fmt.Fprintf(w, "Rolled back OpenCore image for VM %s\n", r.VMName)
			}
		}
		return
	}

	if zh {
		fmt.Fprintf(w, "=== FyRun 迁移报告: %s ===\n", r.VMName)
	} else {
		fmt.Fprintf(w, "=== FyRun Migration Report: %s ===\n", r.VMName)
	}
	fmt.Fprintf(w, "%-24s: %s\n", "VM Directory", r.VMDir)
	fmt.Fprintf(w, "%-24s: %s\n", "Status", formatVMMigrateStatus(r))
	if r.PostCheckError != "" {
		fmt.Fprintf(w, "%-24s: warning: %s\n", "Post-Migrate Check", r.PostCheckError)
	}

	if r.FyRunRunning {
		fmt.Fprintf(w, "%-24s: running (stop before migrating)\n", "FyRun Process")
	}
	if r.ActiveQEMUPID > 0 {
		fmt.Fprintf(w, "%-24s: PID %d (stop legacy QEMU first)\n", "Active qemu.pid", r.ActiveQEMUPID)
	}
	if r.LegacySuspend {
		fmt.Fprintf(w, "%-24s: detected (%s); pass --discard-legacy-suspend to discard\n", "Legacy Suspend", strings.Join(r.LegacySuspendFormats, ", "))
	}
	if r.StorageBus != "" {
		busNote := r.StorageBus
		if r.MidInstallSATA {
			busNote += " (mid-install SATA; finish installation or eject installer first)"
		} else if r.NeedsStorageBusNVMe {
			busNote += " (pass --upgrade-nvme to switch to nvme)"
		}
		fmt.Fprintf(w, "%-24s: %s\n", "Storage Bus", busNote)
	}
	if r.Disk.Path != "" || r.Disk.Format != "" {
		fmt.Fprintf(w, "%-24s: %s\n", "System Disk", formatVMMigrateDisk(r.Disk))
	}
	if r.OpenCore.State != "" {
		fmt.Fprintf(w, "%-24s: %s\n", "OpenCore VirtualSMC", formatVMMigrateOpenCore(r.OpenCore))
	}
	if r.OpenCore.BackupExists && r.OpenCore.BackupPath != "" {
		fmt.Fprintf(w, "%-24s: %s (restore with --rollback)\n", "OpenCore Backup", r.OpenCore.BackupPath)
	}
	if len(r.Blockers) > 0 {
		fmt.Fprintln(w, "Blockers:")
		for _, blk := range r.Blockers {
			fmt.Fprintf(w, "  - [%s] %s\n", blk.Code, blk.Message)
			for _, choice := range blk.Choices {
				fmt.Fprintf(w, "      * %s\n", choice)
			}
		}
	}
	if len(r.Actions) > 0 {
		fmt.Fprintln(w, "Pending Actions:")
		for _, act := range r.Actions {
			if act == "remove_legacy_wireless" {
				if zh {
					fmt.Fprintln(w, "  - FyRun 下暂时没有虚拟 Wi-Fi/蓝牙，有线网络不受影响。")
				} else {
					fmt.Fprintln(w, "  - Virtual Wi-Fi and Bluetooth are currently unavailable in FyRun. Wired networking is unaffected.")
				}
				continue
			}
			fmt.Fprintf(w, "  - %s\n", act)
		}
	}
}

func formatVMMigrateStatus(r vmMigrateReport) string {
	switch {
	case r.Migrated && r.Ready:
		return "migrated (ready for FyRun)"
	case r.Migrated:
		return "migrated"
	case r.Ready:
		return "ready"
	case r.CanMigrate:
		return "migratable"
	default:
		return "blocked"
	}
}

func formatVMMigrateDisk(d vmMigrateDisk) string {
	state := "compatible"
	switch {
	case d.IncompatibleZstd:
		state = "incompatible (zstd QCOW2)"
	case !d.Compatible:
		state = "incompatible"
	}
	if d.Format != "" {
		return fmt.Sprintf("%s [%s] (%s)", state, d.Format, d.Path)
	}
	return fmt.Sprintf("%s (%s)", state, d.Path)
}

func formatVMMigrateOpenCore(oc vmMigrateOpenCore) string {
	summary := oc.State
	if oc.Classification != "" {
		summary += " (" + oc.Classification + ")"
	}
	if len(oc.CustomReasons) > 0 {
		summary += " - " + strings.Join(oc.CustomReasons, "; ")
	} else if len(oc.Issues) > 0 && !oc.Ready {
		summary += " - " + strings.Join(oc.Issues, "; ")
	}
	return summary
}
