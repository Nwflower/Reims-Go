package macosdriver

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/opencore"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/startprep"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const (
	// OpenCorePreFyRunBackupName is the immutable pre-migration OpenCore backup
	// file written inside the VM directory before replacing opencore.qcow2.
	OpenCorePreFyRunBackupName = "opencore.pre-fyrun.qcow2"

	// ActionUpgradeOpenCoreVirtualSMC indicates a standard OpenCore image needs
	// an automatic Lilu + VirtualSMC rebuild for FyRun.
	ActionUpgradeOpenCoreVirtualSMC = "upgrade_opencore_virtualsmc"
	// ActionUpgradeStorageBusNVMe indicates the VM's SATA/AHCI bus can be safely
	// upgraded to NVMe when explicitly requested.
	ActionUpgradeStorageBusNVMe = "upgrade_storage_bus_nvme"

	maxOpenCoreImageBytes = 256 << 20
)

var (
	// ErrMigrationBlocked indicates Preflight found one or more unacknowledged
	// blockers preventing migration.
	ErrMigrationBlocked = errors.New("VM migration to FyRun is blocked")
	// ErrLegacySuspendNotConfirmed indicates legacy suspend state exists and the
	// caller did not explicitly confirm DiscardLegacySuspend.
	ErrLegacySuspendNotConfirmed = errors.New("legacy QEMU suspend state requires explicit confirmation before discarding")
	// ErrOpenCoreBackupMissing indicates Rollback could not find opencore.pre-fyrun.qcow2.
	ErrOpenCoreBackupMissing = errors.New("pre-FyRun OpenCore backup not found")
)

// MigrationBlockerCode identifies a specific preflight blocker.
type MigrationBlockerCode string

const (
	BlockerFyRunRunning     MigrationBlockerCode = "fyrun_running"
	BlockerActiveQEMU       MigrationBlockerCode = "active_qemu_pid"
	BlockerLegacySuspend    MigrationBlockerCode = "legacy_suspend"
	BlockerMidInstallSATA   MigrationBlockerCode = "mid_install_sata"
	BlockerDiskIncompatible MigrationBlockerCode = "disk_incompatible"
	BlockerCustomOpenCore   MigrationBlockerCode = "custom_efi"
	BlockerInvalidOpenCore  MigrationBlockerCode = "invalid_opencore"
	BlockerUnsupportedVM    MigrationBlockerCode = "unsupported_vm"
)

// MigrationBlocker describes a condition that prevents migrating a VM to FyRun.
type MigrationBlocker struct {
	Code            MigrationBlockerCode `json:"code"`
	Message         string               `json:"message"`
	Acknowledgeable bool                 `json:"acknowledgeable,omitempty"`
	Choices         []string             `json:"choices,omitempty"`
}

// OpenCoreMigrationState summarizes OpenCore VirtualSMC readiness.
type OpenCoreMigrationState string

const (
	OpenCoreStateReady        OpenCoreMigrationState = "ready"
	OpenCoreStateNeedsUpgrade OpenCoreMigrationState = "needs_upgrade"
	OpenCoreStateCustomEFI    OpenCoreMigrationState = "custom_efi"
	OpenCoreStateInvalid      OpenCoreMigrationState = "invalid"
)

// DiskMigrationCheck summarizes `fyrun img info` and `fyrun img check` findings
// for the VM's system disk image.
type DiskMigrationCheck struct {
	Path             string   `json:"path"`
	Format           string   `json:"format,omitempty"`
	Compatible       bool     `json:"compatible"`
	Valid            bool     `json:"valid"`
	IncompatibleZstd bool     `json:"incompatible_zstd,omitempty"`
	BackingFile      string   `json:"backing_file,omitempty"`
	SnapshotCount    uint64   `json:"snapshot_count,omitempty"`
	Errors           []string `json:"errors,omitempty"`
}

// MigrationReport is the read-only preflight report produced by FyRunMigrator.Preflight.
type MigrationReport struct {
	VMDir                string                    `json:"vm_dir"`
	Ready                bool                      `json:"ready"`
	CanMigrate           bool                      `json:"can_migrate"`
	Blockers             []MigrationBlocker        `json:"blockers,omitempty"`
	Actions              []string                  `json:"actions,omitempty"`
	FyRunRunning         bool                      `json:"fyrun_running,omitempty"`
	ActiveQEMUPID        int                       `json:"active_qemu_pid,omitempty"`
	LegacySuspend        bool                      `json:"legacy_suspend,omitempty"`
	LegacySuspendFormats []string                  `json:"legacy_suspend_formats,omitempty"`
	MidInstallSATA       bool                      `json:"mid_install_sata,omitempty"`
	StorageBus           string                    `json:"storage_bus,omitempty"`
	NeedsStorageBusNVMe  bool                      `json:"needs_storage_bus_nvme,omitempty"`
	Disk                 DiskMigrationCheck        `json:"disk"`
	OpenCorePath         string                    `json:"opencore_path,omitempty"`
	OpenCoreBackupPath   string                    `json:"opencore_backup_path,omitempty"`
	OpenCoreBackupExists bool                      `json:"opencore_backup_exists,omitempty"`
	OpenCoreState        OpenCoreMigrationState    `json:"opencore_state"`
	OpenCoreStatus       opencore.VirtualSMCStatus `json:"opencore_status"`
}

// HasBlocker reports whether the preflight report contains a blocker with code.
func (r MigrationReport) HasBlocker(code MigrationBlockerCode) bool {
	for _, b := range r.Blockers {
		if b.Code == code {
			return true
		}
	}
	return false
}

// MigrateOptions controls explicit user choices during FyRunMigrator.Migrate.
type MigrateOptions struct {
	// DiscardLegacySuspend must be explicitly set to true by the user to discard
	// legacy QEMU suspend markers (Go or ctl format) instead of reverting to an
	// older release to resume and cleanly shut down.
	DiscardLegacySuspend bool
	// UpgradeStorageBusNVMe explicitly requests updating SATA/AHCI disk
	// controller settings to NVMe when safe (not mid-install).
	UpgradeStorageBusNVMe bool
}

// FyRunImageTool abstracts fyrun.ImgClient operations used by FyRunMigrator.
type FyRunImageTool interface {
	Info(ctx context.Context, path string) (fyrun.ImageInfo, error)
	Check(ctx context.Context, path string) (fyrun.ImageCheckResult, error)
	Convert(ctx context.Context, opts fyrun.ImgConvertOptions) error
}

// FyRunOpenCoreTool abstracts opencore.ESPAssembler operations used by FyRunMigrator.
type FyRunOpenCoreTool interface {
	Inspect(imagePath string) (opencore.VirtualSMCStatus, error)
	Upgrade(srcImagePath string, opts opencore.UpgradeOptions, dstRawPath string) error
}

// FyRunMigrator implements read-only preflight inspection, explicit rollback-safe
// migration, and OpenCore rollback for existing macOS VMs moving to FyRun.
type FyRunMigrator struct {
	Store              registry.Store
	FyRunExe           string
	Img                FyRunImageTool
	OpenCore           FyRunOpenCoreTool
	Guard              startprep.MutationGuard
	UpgradeOpts        opencore.UpgradeOptions
	ResolveUpgradeOpts func(ctx context.Context) (opencore.UpgradeOptions, error)
}

func (m FyRunMigrator) imgTool() FyRunImageTool {
	if m.Img != nil {
		return m.Img
	}
	return fyrun.ImgClient{Exe: m.FyRunExe}
}

func (m FyRunMigrator) openCoreTool() FyRunOpenCoreTool {
	if m.OpenCore != nil {
		return m.OpenCore
	}
	return opencore.ESPAssembler{}
}

// Preflight performs a strictly read-only inspection of vmDir and reports all
// migration blockers and required actions without mutating VM files.
func (m FyRunMigrator) Preflight(ctx context.Context, vmDir string) (MigrationReport, error) {
	if err := ctx.Err(); err != nil {
		return MigrationReport{}, err
	}
	vmDir = strings.TrimSpace(vmDir)
	if vmDir == "" {
		return MigrationReport{}, errors.New("VM directory is required")
	}

	report := MigrationReport{
		VMDir:              vmDir,
		OpenCoreBackupPath: filepath.Join(vmDir, OpenCorePreFyRunBackupName),
		OpenCoreState:      OpenCoreStateInvalid,
	}

	addBlocker := func(code MigrationBlockerCode, msg string) {
		report.Blockers = append(report.Blockers, MigrationBlocker{Code: code, Message: msg})
	}
	st, err := m.Guard.Inspect(vmDir)
	if err != nil {
		return report, fmt.Errorf("inspect VM runtime and legacy state: %w", err)
	}
	if st.FyRunRunning {
		report.FyRunRunning = true
		addBlocker(BlockerFyRunRunning, fmt.Sprintf("VM is currently running under FyRun (PID %d); stop it before migrating", st.FyRunState.PID))
	}
	if st.LegacyQEMURunning {
		report.ActiveQEMUPID = st.LegacyQEMUPID
		addBlocker(BlockerActiveQEMU, fmt.Sprintf("active qemu.pid (PID %d) detected; stop legacy QEMU before migrating to FyRun", st.LegacyQEMUPID))
	}
	if st.Suspended() {
		formats := st.SuspendFormats()
		report.LegacySuspend = true
		report.LegacySuspendFormats = formats
		report.Blockers = append(report.Blockers, MigrationBlocker{
			Code:            BlockerLegacySuspend,
			Message:         fmt.Sprintf("legacy QEMU suspend state found (%s); resume and shut down in the previous release or explicitly discard it", strings.Join(formats, ", ")),
			Acknowledgeable: true,
			Choices: []string{
				"Revert to the previous release, resume the suspended VM, and shut it down cleanly",
				"Explicitly confirm DiscardLegacySuspend=true to remove the legacy suspend state and cold-boot",
			},
		})
	}

	cfg, err := registry.ReadVMConfig(vmDir)
	if err != nil {
		return report, fmt.Errorf("read vm.toml: %w", err)
	}
	if profile, _ := cfg["profile"].(string); strings.TrimSpace(profile) != "" && profile != "q35-x86_64" {
		addBlocker(BlockerUnsupportedVM, fmt.Sprintf("VM profile %q is not supported by FyRun x86_64 migration", profile))
	}

	m.inspectStorageBus(&report, cfg, st.LegacyState)
	m.inspectDisk(ctx, &report, vmDir, cfg)
	m.inspectOpenCore(&report, vmDir, cfg)

	hardBlocker := false
	for _, b := range report.Blockers {
		if !b.Acknowledgeable {
			hardBlocker = true
			break
		}
	}
	report.CanMigrate = !hardBlocker
	report.Ready = len(report.Blockers) == 0 && len(report.Actions) == 0
	return report, nil
}

func (m FyRunMigrator) inspectStorageBus(report *MigrationReport, cfg registry.VMConfig, legacy registry.LegacyState) {
	bus := configuredStorageBus(cfg)
	report.StorageBus = bus
	report.MidInstallSATA = legacy.MidInstallSATA
	if legacy.MidInstallSATA {
		report.Blockers = append(report.Blockers, MigrationBlocker{
			Code:    BlockerMidInstallSATA,
			Message: "mid-install SATA VM has an installer attached; finish installation or eject the installer before switching controller to NVMe",
		})
		return
	}
	if bus == "sata" || bus == "ahci" {
		report.NeedsStorageBusNVMe = true
		report.Actions = append(report.Actions, ActionUpgradeStorageBusNVMe)
	}
}

func (m FyRunMigrator) inspectDisk(ctx context.Context, report *MigrationReport, vmDir string, cfg registry.VMConfig) {
	diskRel, _ := cfg["disk"].(string)
	diskPath := resolveVMFilePath(vmDir, diskRel)
	report.Disk = DiskMigrationCheck{Path: diskPath}
	failDisk := func(isZstd bool, detail, errEntry string) {
		report.Disk.IncompatibleZstd = isZstd
		if errEntry != "" {
			report.Disk.Errors = append(report.Disk.Errors, errEntry)
		}
		report.Blockers = append(report.Blockers, MigrationBlocker{
			Code:    BlockerDiskIncompatible,
			Message: diskIncompatibleMessage(diskPath, isZstd, detail),
		})
	}
	if diskPath == "" {
		report.Disk.Errors = append(report.Disk.Errors, "VM system disk path is missing in vm.toml")
		report.Blockers = append(report.Blockers, MigrationBlocker{Code: BlockerDiskIncompatible, Message: "VM system disk path is missing in vm.toml"})
		return
	}
	if host.IsWindowsRawDevicePath(diskPath) {
		msg := "raw physical disk pass-through is not supported by FyRun migration"
		report.Disk.Errors = append(report.Disk.Errors, msg)
		report.Blockers = append(report.Blockers, MigrationBlocker{Code: BlockerDiskIncompatible, Message: msg})
		return
	}

	zstdHeader := probeQCOW2ZstdHeader(diskPath)
	img := m.imgTool()
	info, infoErr := img.Info(ctx, diskPath)
	if infoErr != nil {
		failDisk(zstdHeader || mentionsZstd(infoErr.Error()), infoErr.Error(), infoErr.Error())
		return
	}
	report.Disk.Format = strings.ToLower(strings.TrimSpace(info.Format))
	if info.BackingFile != nil {
		report.Disk.BackingFile = *info.BackingFile
	}
	if report.Disk.Format != "qcow2" && report.Disk.Format != "raw" {
		msg := fmt.Sprintf("unsupported disk format %q (expected qcow2 or raw)", info.Format)
		report.Disk.Errors = append(report.Disk.Errors, msg)
		report.Blockers = append(report.Blockers, MigrationBlocker{Code: BlockerDiskIncompatible, Message: msg})
		return
	}

	chk, chkErr := img.Check(ctx, diskPath)
	if chkErr != nil {
		failDisk(zstdHeader || mentionsZstd(chkErr.Error()), chkErr.Error(), chkErr.Error())
		return
	}
	report.Disk.Valid = chk.Valid
	report.Disk.SnapshotCount = chk.SnapshotCount
	report.Disk.Errors = append(report.Disk.Errors, chk.Errors...)
	isZstd := zstdHeader || mentionsZstd(strings.Join(chk.Errors, "; "))
	if isZstd || !chk.Valid {
		detail := strings.Join(chk.Errors, "; ")
		if detail == "" && isZstd {
			detail = "zstd-compressed QCOW2 cluster format is not supported by FyRun"
		}
		failDisk(isZstd, detail, "")
		return
	}
	report.Disk.Compatible = true
}

func (m FyRunMigrator) inspectOpenCore(report *MigrationReport, vmDir string, cfg registry.VMConfig) {
	ocPath := resolveOpenCoreImagePath(vmDir, cfg)
	report.OpenCorePath = ocPath
	if st, err := os.Stat(report.OpenCoreBackupPath); err == nil && st.Mode().IsRegular() && st.Size() > 0 {
		report.OpenCoreBackupExists = true
	}
	failOC := func(state OpenCoreMigrationState, code MigrationBlockerCode, msg string) {
		report.OpenCoreState = state
		report.Blockers = append(report.Blockers, MigrationBlocker{Code: code, Message: msg})
	}
	if ocPath == "" {
		failOC(OpenCoreStateInvalid, BlockerInvalidOpenCore, "OpenCore image path is missing in vm.toml")
		return
	}

	status, err := m.openCoreTool().Inspect(ocPath)
	report.OpenCoreStatus = status
	if err != nil || status.Classification == opencore.EFIClassInvalid {
		detail := strings.Join(status.Issues, "; ")
		if err != nil {
			detail = err.Error()
		}
		failOC(OpenCoreStateInvalid, BlockerInvalidOpenCore, fmt.Sprintf("OpenCore image %s is unreadable or invalid: %s", filepath.Base(ocPath), detail))
		return
	}
	switch {
	case status.Ready:
		report.OpenCoreState = OpenCoreStateReady
	case status.CanAutoUpgrade:
		report.OpenCoreState = OpenCoreStateNeedsUpgrade
		report.Actions = append(report.Actions, ActionUpgradeOpenCoreVirtualSMC)
	case status.Classification == opencore.EFIClassCustom:
		failOC(OpenCoreStateCustomEFI, BlockerCustomOpenCore, fmt.Sprintf("custom OpenCore EFI detected (%s); refusing automatic overwrite", strings.Join(status.CustomReasons, "; ")))
	default:
		failOC(OpenCoreStateInvalid, BlockerInvalidOpenCore, fmt.Sprintf("OpenCore image %s cannot be upgraded automatically: %s", filepath.Base(ocPath), strings.Join(status.Issues, "; ")))
	}
}

// Migrate performs an explicit, rollback-safe migration under VM lock:
//   - re-runs Preflight under VM lock and refuses any unacknowledged blocker;
//   - removes legacy suspend markers ONLY when opts.DiscardLegacySuspend is true;
//   - upgrades standard OpenCore images with a preserved opencore.pre-fyrun.qcow2
//     backup, raw->qcow2 conversion, post-convert Inspect verification, and
//     atomic replacement;
//   - updates storage_bus/disk_controller to nvme ONLY when safe and explicitly
//     requested via opts.UpgradeStorageBusNVMe through registry.Store.UpdateVMConfig.
func (m FyRunMigrator) Migrate(ctx context.Context, vmDir string, opts MigrateOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	vmDir = strings.TrimSpace(vmDir)
	if vmDir == "" {
		return errors.New("VM directory is required")
	}

	report, err := m.migrateUnderVMLock(ctx, vmDir, opts)
	if err != nil {
		return err
	}

	if opts.UpgradeStorageBusNVMe && report.NeedsStorageBusNVMe && !report.MidInstallSATA {
		if err := m.upgradeStorageBusToNVMe(ctx, vmDir); err != nil {
			return err
		}
	}
	return nil
}

func (m FyRunMigrator) migrateUnderVMLock(ctx context.Context, vmDir string, opts MigrateOptions) (MigrationReport, error) {
	release, err := reims.LockVMOperation(vmDir)
	if err != nil {
		return MigrationReport{}, fmt.Errorf("lock VM for FyRun migration: %w", err)
	}
	defer release()

	report, err := m.Preflight(ctx, vmDir)
	if err != nil {
		return report, err
	}
	if err := validateMigrationBlockers(report, opts); err != nil {
		return report, err
	}
	if opts.UpgradeStorageBusNVMe && report.NeedsStorageBusNVMe && strings.TrimSpace(m.Store.Dir) == "" {
		return report, errors.New("registry Store.Dir is required to update storage_bus to nvme")
	}

	if report.LegacySuspend && opts.DiscardLegacySuspend {
		if err := removeLegacySuspendMarkers(vmDir); err != nil {
			return report, err
		}
		st, err := m.Guard.Inspect(vmDir)
		if err != nil {
			return report, fmt.Errorf("verify legacy suspend removal: %w", err)
		}
		if st.Suspended() {
			return report, fmt.Errorf("legacy suspend state still present after cleanup (%s)", strings.Join(st.SuspendFormats(), ", "))
		}
	}

	if report.OpenCoreState == OpenCoreStateNeedsUpgrade {
		if err := m.upgradeOpenCoreLocked(ctx, vmDir, report.OpenCorePath, report.OpenCoreBackupPath); err != nil {
			return report, err
		}
	}
	return report, nil
}

func validateMigrationBlockers(report MigrationReport, opts MigrateOptions) error {
	var unacked []string
	var suspendBlocked bool
	for _, b := range report.Blockers {
		if b.Code == BlockerLegacySuspend && opts.DiscardLegacySuspend {
			continue
		}
		if b.Code == BlockerLegacySuspend {
			suspendBlocked = true
		}
		unacked = append(unacked, fmt.Sprintf("[%s] %s", b.Code, b.Message))
	}
	if len(unacked) == 0 {
		return nil
	}
	if suspendBlocked && len(unacked) == 1 {
		return fmt.Errorf("%w: %s", ErrLegacySuspendNotConfirmed, unacked[0])
	}
	return fmt.Errorf("%w: %s", ErrMigrationBlocked, strings.Join(unacked, "; "))
}

func (m FyRunMigrator) upgradeOpenCoreLocked(ctx context.Context, vmDir, ocPath, backupPath string) error {
	upOpts := m.UpgradeOpts
	if m.ResolveUpgradeOpts != nil {
		var err error
		upOpts, err = m.ResolveUpgradeOpts(ctx)
		if err != nil {
			return fmt.Errorf("resolve OpenCore upgrade inputs: %w", err)
		}
	}

	if err := ensurePreFyRunBackup(ocPath, backupPath); err != nil {
		return err
	}

	tmpDir, err := os.MkdirTemp(vmDir, ".fyrun-oc-upgrade-*")
	if err != nil {
		return fmt.Errorf("create OpenCore staging directory: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	ocTool := m.openCoreTool()
	rawESP := filepath.Join(tmpDir, "opencore.raw")
	if err := ocTool.Upgrade(ocPath, upOpts, rawESP); err != nil {
		return fmt.Errorf("build upgraded VirtualSMC OpenCore ESP: %w", err)
	}

	stagePath := rawESP
	if strings.EqualFold(filepath.Ext(ocPath), ".qcow2") {
		stagePath = filepath.Join(tmpDir, "opencore.qcow2")
		if err := m.imgTool().Convert(ctx, fyrun.ImgConvertOptions{
			Src:       rawESP,
			Dst:       stagePath,
			SrcFormat: "raw",
			DstFormat: "qcow2",
			Overwrite: true,
		}); err != nil {
			return fmt.Errorf("convert upgraded OpenCore ESP to qcow2: %w", err)
		}
	}

	verified, err := ocTool.Inspect(stagePath)
	if err != nil {
		return fmt.Errorf("re-verify upgraded OpenCore image: %w", err)
	}
	if !verified.Ready {
		return fmt.Errorf("upgraded OpenCore image failed VirtualSMC verification: %s", strings.Join(verified.Issues, "; "))
	}

	if err := atomicWriteFromFile(ocPath, stagePath); err != nil {
		return fmt.Errorf("atomically replace OpenCore image %s: %w", filepath.Base(ocPath), err)
	}
	return nil
}

func (m FyRunMigrator) upgradeStorageBusToNVMe(ctx context.Context, vmDir string) error {
	return m.Store.UpdateVMConfig(ctx, vmDir, func(c registry.VMConfig) error {
		st, err := m.Guard.Inspect(vmDir)
		if err != nil {
			return err
		}
		if st.FyRunRunning {
			return startprep.ErrFyRunRunning
		}
		if st.LegacyQEMURunning {
			return startprep.ErrLegacyQEMURunning
		}
		if st.Suspended() {
			return startprep.ErrLegacySuspended
		}
		q := c.Table("q35")
		if q == nil {
			return errors.New("missing [q35] table in vm.toml")
		}
		if inst, _ := q["installer"].(string); strings.TrimSpace(inst) != "" {
			return registry.ErrInstallerAttached
		}
		q["disk_controller"] = "nvme"
		if _, ok := q["storage_bus"]; ok {
			q["storage_bus"] = "nvme"
		}
		if _, ok := c["storage_bus"]; ok {
			c["storage_bus"] = "nvme"
		}
		return nil
	})
}

// Rollback atomically restores opencore.pre-fyrun.qcow2 back to opencore.qcow2
// while preserving the original backup file so reverting to the previous release
// boots the old VM cleanly and retries remain idempotent.
func (m FyRunMigrator) Rollback(ctx context.Context, vmDir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	vmDir = strings.TrimSpace(vmDir)
	if vmDir == "" {
		return errors.New("VM directory is required")
	}

	release, err := m.Guard.LockAndCheck(ctx, vmDir, filepath.Base(vmDir), "rolling back OpenCore")
	if err != nil {
		return err
	}
	defer release()

	backupPath := filepath.Join(vmDir, OpenCorePreFyRunBackupName)
	st, err := os.Stat(backupPath)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrOpenCoreBackupMissing, backupPath)
	}
	if err != nil {
		return fmt.Errorf("stat OpenCore backup %s: %w", backupPath, err)
	}
	if !st.Mode().IsRegular() || st.Size() <= 0 {
		return fmt.Errorf("invalid OpenCore backup file %s", backupPath)
	}

	var cfg registry.VMConfig
	if readCfg, readErr := registry.ReadVMConfig(vmDir); readErr == nil {
		cfg = readCfg
	}
	ocPath := resolveOpenCoreImagePath(vmDir, cfg)
	if ocPath == "" {
		ocPath = filepath.Join(vmDir, "opencore.qcow2")
	}
	if err := atomicWriteFromFile(ocPath, backupPath); err != nil {
		return fmt.Errorf("restore OpenCore backup to %s: %w", filepath.Base(ocPath), err)
	}
	return nil
}

func ensurePreFyRunBackup(ocPath, backupPath string) error {
	if st, err := os.Lstat(backupPath); err == nil {
		if !st.Mode().IsRegular() || st.Size() <= 0 {
			return fmt.Errorf("existing OpenCore backup %s is not a valid regular file", backupPath)
		}
		// Never clobber the original pre-migration backup on retry.
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect OpenCore backup %s: %w", backupPath, err)
	}
	if err := atomicWriteFromFile(backupPath, ocPath); err != nil {
		return fmt.Errorf("create OpenCore backup %s: %w", filepath.Base(backupPath), err)
	}
	return nil
}

func atomicWriteFromFile(dstPath, srcPath string) error {
	st, err := os.Stat(srcPath)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() <= 0 {
		return fmt.Errorf("%s is not a regular non-empty file", srcPath)
	}
	if st.Size() > maxOpenCoreImageBytes {
		return fmt.Errorf("%s exceeds %d-byte OpenCore image safety limit", srcPath, maxOpenCoreImageBytes)
	}
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return err
	}
	return atomicfile.Write(dstPath, data, 0o600)
}

func removeLegacySuspendMarkers(vmDir string) error {
	if err := reims.RemoveSuspendState(vmDir); err != nil {
		return fmt.Errorf("remove Go suspend state: %w", err)
	}
	for _, name := range []string{"suspended", "suspended.part", ".reims-go-resume.json"} {
		p := filepath.Join(vmDir, name)
		st, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect legacy suspend marker %s: %w", name, err)
		}
		if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("remove legacy suspend marker %s: %w", name, err)
			}
			continue
		}
		if err := os.RemoveAll(p); err != nil {
			return fmt.Errorf("remove legacy suspend directory %s: %w", name, err)
		}
	}
	return nil
}

func configuredStorageBus(cfg registry.VMConfig) string {
	q := cfg.Table("q35")
	for _, raw := range []any{q["disk_controller"], q["storage_bus"], cfg["storage_bus"]} {
		if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
			return strings.ToLower(strings.TrimSpace(s))
		}
	}
	return "ahci"
}

func resolveVMFilePath(vmDir, rel string) string {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return ""
	}
	if host.IsWindowsRawDevicePath(rel) || filepath.IsAbs(rel) {
		return rel
	}
	return filepath.Join(vmDir, rel)
}

func resolveOpenCoreImagePath(vmDir string, cfg registry.VMConfig) string {
	if cfg != nil {
		if q := cfg.Table("q35"); q != nil {
			if oc, _ := q["opencore"].(string); strings.TrimSpace(oc) != "" {
				return resolveVMFilePath(vmDir, oc)
			}
		}
	}
	if p := opencore.ResolveOpenCorePath(vmDir); p != "" {
		return p
	}
	return filepath.Join(vmDir, "opencore.qcow2")
}

func probeQCOW2ZstdHeader(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [105]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return false
	}
	if string(hdr[0:4]) != "QFI\xfb" {
		return false
	}
	ver := binary.BigEndian.Uint32(hdr[4:8])
	if ver < 3 {
		return false
	}
	hdrLen := binary.BigEndian.Uint32(hdr[100:104])
	return hdrLen >= 105 && hdr[104] == 1
}

func mentionsZstd(msg string) bool {
	low := strings.ToLower(msg)
	return strings.Contains(low, "zstd") || strings.Contains(low, "compression type")
}

func diskIncompatibleMessage(diskPath string, isZstd bool, detail string) string {
	base := filepath.Base(diskPath)
	if isZstd {
		return fmt.Sprintf("disk %s uses zstd QCOW2 compression incompatible with FyRun; decompress/convert it to standard QCOW2 before migrating (%s)", base, detail)
	}
	return fmt.Sprintf("disk %s failed FyRun QCOW2 compatibility check: %s", base, detail)
}
