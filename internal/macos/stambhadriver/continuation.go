package stambhadriver

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

const (
	InstallStageRestorePending = driver.InstallStageRestorePending
	InstallStageRestoring      = driver.InstallStageRestoring
	InstallStageFirstBoot      = driver.InstallStageFirstBoot
	InstallStageSetupAssistant = driver.InstallStageSetupAssistant
	InstallStageReady          = driver.InstallStageReady

	DefaultRestoreTimeout        = 4 * time.Hour
	DefaultRestoreSilenceTimeout = 20 * time.Minute
	DefaultFirstBootTimeout      = 20 * time.Minute
	defaultSupervisePoll         = time.Second

	stambhaWatchLockName = ".stambha-watch.lock"
	fdrDeniedErrorText   = "Apple denied device provisioning (FDR DeviceAuth). The ARM installation could not finish."
)

var (
	ErrAlreadySupervised = driver.ErrAlreadySupervised

	reANSIControl    = regexp.MustCompile(`\x1b\[[0-9;?=]*[a-zA-Z]`)
	reInstallStage   = regexp.MustCompile(`^INSTALL STAGE step=([^\s]+) elapsed=(\d+) s image=(.+)$`)
	reInstallImage   = regexp.MustCompile(`^(\d+)/(\d+) MiB \((\d+)%\)$`)
	reUserProgress   = regexp.MustCompile(`(?:^|GUEST\|\s*)restore-step-user-progress\s*=\s*(\d+)\s*$`)
	reHostMemGuest   = regexp.MustCompile(`\bguest=(\d+)M\b`)
	reReimsPresent   = regexp.MustCompile(`ReimsGraphics: present ([1-9]\d*) shown, status 0`)
	reAMRError       = regexp.MustCompile(`"?AMRError"?\s*:\s*(?:Integer\()?(-?\d+)\)?`)
	reCheckpointFail = regexp.MustCompile(`CHECKPOINT FAILURE:\(FAILURE:(-?\d+)\)`)
)

type stambhaInstallState struct {
	Stage           string `json:"stage,omitempty"`
	LogOffset       int64  `json:"log_offset,omitempty"`
	RepairRestarted bool   `json:"repair_restarted,omitempty"`
	StartedAt       string `json:"started_at,omitempty"`
	LastError       string `json:"last_error,omitempty"`
	LastNotice      string `json:"last_notice,omitempty"`
	UserStopped     bool   `json:"user_stopped,omitempty"`
}

type (
	InstallProgress  = driver.InstallProgress
	InstallUpdate    = driver.InstallUpdate
	SuperviseOptions = driver.SuperviseOptions
)

func parseNonZeroAMRError(line string) string {
	m := reAMRError.FindStringSubmatch(line)
	if len(m) != 2 {
		return ""
	}
	code := strings.TrimSpace(m[1])
	if code == "" || code == "0" {
		return ""
	}
	return code
}

func parseCheckpointFailureCode(line string) string {
	m := reCheckpointFail.FindStringSubmatch(line)
	if len(m) != 2 {
		return ""
	}
	code := strings.TrimSpace(m[1])
	if code == "" || code == "0" {
		return ""
	}
	return code
}

func formatStockRestoreRefusedError(code string) string {
	if c := strings.TrimSpace(code); c != "" {
		return fmt.Sprintf("Apple's restore service refused this virtual device (restore error %s); the standard restore did not complete in the measured setup — create the VM again with development restore mode on", c)
	}
	return "Apple's restore service refused this virtual device; the standard restore did not complete in the measured setup — create the VM again with development restore mode on"
}

func formatSilenceRule(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		mins := int(d / time.Minute)
		if mins == 1 {
			return "serial log silent for 1 minute"
		}
		return fmt.Sprintf("serial log silent for %d minutes", mins)
	}
	return fmt.Sprintf("serial log silent for %s", d)
}

func parseRestoreStartedAt(raw string, fallback time.Time) time.Time {
	if s := strings.TrimSpace(raw); s != "" {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t
		}
	}
	return fallback
}

func cleanSerialLine(raw string) string {
	cleaned := reANSIControl.ReplaceAllString(raw, "")
	return strings.TrimSpace(cleaned)
}

func cleanInstallerDetail(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, " |"); idx >= 0 {
		s = s[:idx]
	}
	if idx := strings.LastIndex(s, " ms="); idx >= 0 {
		if _, err := strconv.Atoi(strings.TrimSpace(s[idx+4:])); err == nil {
			s = s[:idx]
		}
	}
	return strings.TrimSpace(s)
}

func classifyRestorePhase(step string) string {
	low := strings.ToLower(strings.TrimSpace(step))
	switch {
	case low == "":
		return "booting"
	case strings.HasPrefix(low, "set_bootable"),
		strings.HasPrefix(low, "seal_"),
		strings.HasPrefix(low, "create_system_snapshot"),
		strings.HasPrefix(low, "create system snapshot"),
		strings.HasPrefix(low, "set_autoboot_delay"),
		strings.HasPrefix(low, "set autoboot delay"),
		strings.HasPrefix(low, "unmount_filesystems"),
		strings.HasPrefix(low, "cleanup_"),
		strings.HasPrefix(low, "cleanup "):
		return "sealing"
	case strings.HasPrefix(low, "create_protected_filesystems"),
		strings.HasPrefix(low, "create_production_"),
		strings.HasPrefix(low, "create production "),
		strings.HasPrefix(low, "create_volume_group"),
		strings.HasPrefix(low, "reserve_overprov_space"),
		strings.HasPrefix(low, "install_regulatory_images"),
		strings.HasPrefix(low, "install regulatory images"),
		strings.HasPrefix(low, "read_new_os_build_version"),
		strings.HasPrefix(low, "install_splat"),
		strings.HasPrefix(low, "install splat"),
		strings.HasPrefix(low, "generate_boot_policies"),
		strings.HasPrefix(low, "preserve_source_boot_objects"),
		strings.HasPrefix(low, "preserve source boot objects"),
		strings.HasPrefix(low, "generate_default_local_policy"),
		strings.HasPrefix(low, "populate_"),
		strings.HasPrefix(low, "populate "),
		strings.HasPrefix(low, "bless_"),
		strings.HasPrefix(low, "bless "),
		strings.HasPrefix(low, "boot_global_centauri_preboot"),
		strings.HasPrefix(low, "boot_global_centauri_paired_recovery"),
		strings.HasPrefix(low, "restored_fixup_system"),
		strings.HasPrefix(low, "install_kernel_cache"),
		strings.HasPrefix(low, "write_ticket"),
		strings.HasPrefix(low, "check_mounted"),
		strings.HasPrefix(low, "fixup_var"),
		strings.HasPrefix(low, "create_partition_mountpoints"),
		strings.HasPrefix(low, "attest_restore"),
		strings.HasPrefix(low, "set_one_time_boot_command"),
		strings.HasPrefix(low, "set_nvram_variables"),
		strings.HasPrefix(low, "persistent_boot_args"),
		strings.HasPrefix(low, "set_tdm"),
		strings.HasPrefix(low, "recovery_os_"),
		strings.HasPrefix(low, "fsck_recovery_"),
		strings.HasPrefix(low, "fsck recovery "),
		strings.HasPrefix(low, "mount_recovery_"),
		strings.HasPrefix(low, "mount recovery "),
		strings.HasPrefix(low, "macos_"),
		strings.HasPrefix(low, "macos "),
		strings.HasPrefix(low, "set_boot_command"):
		return "boot_policy"
	case strings.HasPrefix(low, "restore_system_image"),
		strings.HasPrefix(low, "write_persistent_files"),
		strings.HasPrefix(low, "perform_short_prepare"),
		strings.HasPrefix(low, "perform_restore_installing"),
		strings.HasPrefix(low, "fdr_restore_"),
		strings.HasPrefix(low, "fdr_prepare"),
		strings.HasPrefix(low, "fdr_recover"),
		strings.HasPrefix(low, "fdr recover"),
		strings.HasPrefix(low, "fdr_auto_"),
		strings.HasPrefix(low, "fdr_verify_"),
		strings.HasPrefix(low, "verify_fdr_"),
		strings.HasPrefix(low, "stage_fdr_"),
		strings.HasPrefix(low, "ensure_fdr_"),
		strings.HasPrefix(low, "update_"),
		strings.HasPrefix(low, "update "),
		strings.HasPrefix(low, "install_fud"),
		strings.HasPrefix(low, "await_update_"),
		strings.HasPrefix(low, "await update "),
		strings.HasPrefix(low, "boot_global_centauri_host"),
		strings.HasPrefix(low, "commit_sep_os"),
		strings.HasPrefix(low, "commit sep os"),
		strings.HasPrefix(low, "await_system_image_invert_retry"):
		return "writing_image"
	case strings.HasPrefix(low, "preload_keys_for_fsck"),
		strings.HasPrefix(low, "fsck_filesystems"),
		strings.HasPrefix(low, "mount_system_partition"),
		strings.HasPrefix(low, "unmount_unconditionally"),
		strings.HasPrefix(low, "clean_"),
		strings.HasPrefix(low, "clear_"),
		strings.HasPrefix(low, "clear "),
		strings.HasPrefix(low, "format_"),
		strings.HasPrefix(low, "format "),
		strings.HasPrefix(low, "create_filesystem_partitions"),
		strings.HasPrefix(low, "perform_main_os_prepare"),
		strings.HasPrefix(low, "reload_filesystem_partitions"),
		strings.HasPrefix(low, "find_volumes_after_format"),
		strings.HasPrefix(low, "prepare_for_system_image"),
		strings.HasPrefix(low, "prepare for system image"),
		strings.HasPrefix(low, "init_gigalocker"),
		strings.HasPrefix(low, "init gigalocker"),
		strings.HasPrefix(low, "init_permanent_update_volume"),
		strings.HasPrefix(low, "init permanent update volume"),
		strings.HasPrefix(low, "mount_filesystem"),
		strings.HasPrefix(low, "mount filesystem"):
		return "formatting"
	default:
		return "booting"
	}
}

func summarizeInstallProgress(p InstallProgress) plugin.LocalizedText {
	switch p.Stage {
	case InstallStageRestorePending:
		return plugin.LocalizedText{
			ZhCN: "安装介质已就绪，启动虚拟机开始写入 macOS 系统（约 30–35 分钟，期间不显示窗口）",
			EnUS: "Installation media is ready; start the VM to restore macOS (about 30–35 minutes, no window opens)",
		}
	case InstallStageRestoring:
		if p.CompleteMarkerSeen {
			return plugin.LocalizedText{
				ZhCN: "系统恢复完成，正在自动重启并配置图形组件",
				EnUS: "System restore complete; restarting automatically to configure graphics",
			}
		}
		switch p.PhaseKey {
		case "formatting":
			return plugin.LocalizedText{
				ZhCN: "正在分区并格式化虚拟系统盘",
				EnUS: "Partitioning and formatting the virtual system disk",
			}
		case "writing_image":
			if p.ImageTotalMiB > 0 {
				return plugin.LocalizedText{
					ZhCN: fmt.Sprintf("正在写入 macOS 系统镜像（%d / %d MiB）", p.ImageDoneMiB, p.ImageTotalMiB),
					EnUS: fmt.Sprintf("Writing the macOS system image (%d / %d MiB)", p.ImageDoneMiB, p.ImageTotalMiB),
				}
			}
			return plugin.LocalizedText{
				ZhCN: "正在写入 macOS 系统镜像",
				EnUS: "Writing the macOS system image",
			}
		case "boot_policy":
			return plugin.LocalizedText{
				ZhCN: "正在生成启动策略与恢复分区",
				EnUS: "Building boot policies and the recovery volume",
			}
		case "sealing":
			return plugin.LocalizedText{
				ZhCN: "正在密封系统宗卷并建立快照",
				EnUS: "Sealing the system volume and creating the system snapshot",
			}
		default:
			return plugin.LocalizedText{
				ZhCN: "正在启动 ARM 恢复环境（恢复期间不打开虚拟机窗口）",
				EnUS: "Starting the ARM recovery environment (no VM window opens during restore)",
			}
		}
	case InstallStageFirstBoot:
		if p.BundleRepairRestart {
			return plugin.LocalizedText{
				ZhCN: "图形组件已就绪，正在自动重启进入 macOS 设置助理",
				EnUS: "Graphics bundle ready; restarting automatically into macOS Setup Assistant",
			}
		}
		return plugin.LocalizedText{
			ZhCN: "首次启动：正在配置 Metal 图形驱动目录，完成后自动重启",
			EnUS: "First boot: preparing Metal graphics directories; restarts automatically",
		}
	case InstallStageSetupAssistant:
		if p.FrameReady {
			return plugin.LocalizedText{
				ZhCN: "在虚拟机窗口中完成设置助理",
				EnUS: "Finish Setup Assistant in the VM window",
			}
		}
		return plugin.LocalizedText{
			ZhCN: "正在启动已安装的 macOS 并打开图形窗口（约 1–4 分钟）",
			EnUS: "Starting installed macOS and opening the graphics window (about 1–4 minutes)",
		}
	default:
		return plugin.LocalizedText{
			ZhCN: "系统已就绪",
			EnUS: "System ready",
		}
	}
}

// ParseInstallSerial parses serial log lines starting from the current boot or
// restore attempt's offset and computes progress, readiness, and fatal markers.
func ParseInstallSerial(r io.Reader, restorePending bool, devRestore bool, currentStage string) (InstallProgress, error) {
	stage := currentStage
	if restorePending {
		stage = InstallStageRestoring
	} else if stage == "" {
		stage = InstallStageReady
	}
	p := InstallProgress{
		Stage:    stage,
		Percent:  -1,
		Headless: restorePending,
	}
	if restorePending {
		p.Percent = 0
		p.PhaseKey = "booting"
	}

	expectedMarker := stockRestoreCompleteMarker
	if devRestore {
		expectedMarker = developmentRestoreCompleteMarker
	}

	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)

	userPct := -1
	imagePct := -1
	fdrDenied := false
	installRefused := false
	var transfer transferEvidence
	amrError := ""
	checkpointFail := ""
	var hardFatal string

	for scanner.Scan() {
		line := cleanSerialLine(scanner.Text())
		if line == "" {
			continue
		}

		if strings.HasPrefix(line, "HOST MEMORY ") {
			if m := reHostMemGuest.FindStringSubmatch(line); len(m) == 2 {
				if v, err := strconv.Atoi(m[1]); err == nil && v > 0 {
					p.GuestMemMiB = v
				}
			}
		}

		if restorePending {
			transfer.observe(line)
			if code := parseNonZeroAMRError(line); code != "" {
				amrError = code
			}
			if checkpointFail == "" {
				if code := parseCheckpointFailureCode(line); code != "" {
					checkpointFail = code
				}
			}
		}
		if strings.HasPrefix(line, "STELA FATAL") || strings.Contains(line, "STELA FATAL") {
			hardFatal = "ARM firmware fatal error: " + line
		}
		if strings.HasPrefix(line, "INSTALL REFUSED") || strings.Contains(line, "INSTALL REFUSED") {
			installRefused = true
			hardFatal = "ARM macOS restore refused: " + line
		}
		if strings.Contains(line, "DeviceAuth get SCRT failed") {
			fdrDenied = true
		}

		if restorePending {
			if line == expectedMarker {
				p.CompleteMarkerSeen = true
			}
			if m := reInstallStage.FindStringSubmatch(line); len(m) == 4 {
				p.Step = m[1]
				if sec, err := strconv.Atoi(m[2]); err == nil {
					p.ElapsedSec = sec
				}
				p.PhaseKey = classifyRestorePhase(p.Step)
				if im := reInstallImage.FindStringSubmatch(strings.TrimSpace(m[3])); len(im) == 4 {
					if done, err := strconv.ParseInt(im[1], 10, 64); err == nil {
						p.ImageDoneMiB = done
					}
					if total, err := strconv.ParseInt(im[2], 10, 64); err == nil {
						p.ImageTotalMiB = total
					}
					if pct, err := strconv.Atoi(im[3]); err == nil {
						imagePct = pct
					}
				}
				continue
			}
			if m := reUserProgress.FindStringSubmatch(line); len(m) == 2 {
				if v, err := strconv.Atoi(m[1]); err == nil && v >= 0 && v <= 100 {
					if v > userPct {
						userPct = v
					}
				}
				continue
			}
			if after, ok := strings.CutPrefix(line, "STEP DETAIL installer:"); ok {
				detail := cleanInstallerDetail(after)
				if detail != "" {
					if p.Step == "" {
						p.Step = detail
					}
					if phase := classifyRestorePhase(detail); phase != "booting" || p.PhaseKey == "" {
						p.PhaseKey = phase
					}
				}
				continue
			}
			if strings.HasPrefix(line, "STELA RESTART code=0x15") {
				p.RestartCode15 = true
			}
			continue
		}

		// Installed boots (first_boot, setup_assistant, normal).
		if strings.HasPrefix(line, "BOOT macOS, single-user to repair the Metal plugin") {
			p.PhaseKey = "bundle_repair"
			p.Step = "bundle_repair"
		} else if strings.Contains(line, "BUNDLE REPAIR directories created; restarting") {
			p.BundleRepairRestart = true
			p.PhaseKey = "bundle_repair"
			p.Step = "bundle_repair_restarting"
		} else if strings.HasPrefix(line, "BOOT macOS (") {
			if p.PhaseKey == "" {
				p.PhaseKey = "booting_macos"
			}
		}
		if strings.HasPrefix(line, "STELA RESTART code=0x15") {
			p.RestartCode15 = true
		}
		if strings.Contains(line, "STOP reset: Restart: apple-wdt:") {
			p.WatchdogReset = true
		}
		if strings.HasPrefix(line, "STELA POWER-OFF code=0x17") || strings.Contains(line, "STOP reset: PowerOff:") {
			p.PowerOff = true
		}
		if reReimsPresent.MatchString(line) {
			p.FrameReady = true
		}
		if strings.Contains(line, "RGFX: newUserClient") {
			switch {
			case strings.Contains(line, "from Language Chooser["), strings.Contains(line, "from Setup Assistant["):
				p.LanguageOrSetupSeen = true
			case strings.Contains(line, "from Finder["):
				p.DesktopOrLoginReady = true
			case strings.Contains(line, "from SecurityAgent[") && !p.LanguageOrSetupSeen:
				p.DesktopOrLoginReady = true
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return p, err
	}

	if restorePending {
		pct := 0
		if userPct > pct {
			pct = userPct
		}
		// Apple's image counter runs from 0% to 100% while user-progress sits at 23-24%,
		// then stays at 100% for the remaining boot-policy and sealing steps. Map active
		// image writing into 24-85% so progress advances smoothly and never hits 100% early.
		if imagePct > 0 && userPct <= 24 {
			mapped := 24 + (imagePct*61)/100
			if mapped > pct {
				pct = mapped
			}
		}
		if pct >= 100 && !p.CompleteMarkerSeen {
			pct = 99
		}
		if p.CompleteMarkerSeen {
			pct = 100
		}
		p.Percent = pct
	}

	if restorePending && !p.CompleteMarkerSeen && installRefused && !fdrDenied &&
		transfer.matchesRefusal(amrError, hardFatal) {
		p.FailureReason = transferFailure
	} else if restorePending && !devRestore && !p.CompleteMarkerSeen {
		if fdrDenied {
			p.FailureReason = fdrDeniedErrorText
		} else if installRefused || amrError != "" {
			code := amrError
			if code == "" {
				code = checkpointFail
			}
			p.FailureReason = formatStockRestoreRefusedError(code)
		} else if hardFatal != "" {
			p.FailureReason = hardFatal
		}
	} else if hardFatal != "" {
		p.FailureReason = hardFatal
	} else if fdrDenied && !p.CompleteMarkerSeen && (!restorePending || !devRestore) {
		p.FailureReason = fdrDeniedErrorText
	}

	p.FailureReason = conciseInstallError(p.FailureReason)
	if !restorePending && p.DesktopOrLoginReady {
		p.Stage = InstallStageReady
	}
	p.Summary = summarizeInstallProgress(p)
	return p, nil
}

func currentSerialSize(dir string) int64 {
	// The size kept in the directory entry can lag behind while another
	// process writes the file, so it is read through a handle.
	f, err := os.Open(filepath.Join(dir, "serial.log"))
	if err != nil {
		return 0
	}
	defer f.Close()
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return 0
	}
	return end
}

func readInstallSerialFrom(dir string, offset int64, restorePending, devRestore bool, stage string) (InstallProgress, error) {
	f, err := os.Open(filepath.Join(dir, "serial.log"))
	if errors.Is(err, os.ErrNotExist) {
		base := InstallProgress{Stage: stage, Percent: -1, Headless: restorePending}
		if restorePending {
			base.Percent = 0
			base.PhaseKey = "booting"
		}
		base.Summary = summarizeInstallProgress(base)
		return base, nil
	}
	if err != nil {
		return InstallProgress{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return InstallProgress{}, err
	}
	if offset > 0 && offset <= info.Size() {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return InstallProgress{}, err
		}
	}
	return ParseInstallSerial(f, restorePending, devRestore, stage)
}

func latestGuestMemoryMiB(dir string) int {
	f, err := os.Open(filepath.Join(dir, "serial.log"))
	if err != nil {
		return 0
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0
	}
	const tailBytes = 512 * 1024
	if info.Size() > tailBytes {
		_, _ = f.Seek(info.Size()-tailBytes, io.SeekStart)
	}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	guest := 0
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "HOST MEMORY ") {
			if m := reHostMemGuest.FindStringSubmatch(line); len(m) == 2 {
				if v, err := strconv.Atoi(m[1]); err == nil && v > 0 {
					guest = v
				}
			}
		}
	}
	return guest
}

// inspectStambhaInstallState computes the non-mutating Phase, Ready, and DriverData
// fields for StambhaDriver.Show.
func inspectStambhaInstallState(dir string, profile stambhaProfile, running bool) (phase string, ready *bool, fields map[string]any) {
	fields = make(map[string]any)
	trueVal, falseVal := true, false

	switch {
	case profile.Restore != nil && !profile.Restore.Started:
		prog := InstallProgress{Stage: InstallStageRestorePending, Percent: 0, Headless: true}
		prog.Summary = summarizeInstallProgress(prog)
		phase = driver.PhaseInstaller
		fields["install_stage"] = InstallStageRestorePending
		fields["install_step_zh"] = prog.Summary.ZhCN
		fields["install_step_en"] = prog.Summary.EnUS
		fields["headless_restore"] = true
		if profile.Restore.LastError != "" {
			setInstallError(fields, profile.Restore.LastError)
		}
		return phase, nil, fields

	case profile.Restore != nil && profile.Restore.Started:
		prog, _ := readInstallSerialFrom(dir, profile.Restore.LogOffset, true, profile.Restore.DevelopmentRestore, InstallStageRestoring)
		phase = driver.PhaseInstaller
		if running {
			ready = &falseVal
			fields["headless_restore"] = true
		}
		fields["install_stage"] = InstallStageRestoring
		fields["install_step"] = prog.Step
		fields["install_step_zh"] = prog.Summary.ZhCN
		fields["install_step_en"] = prog.Summary.EnUS
		fields["install_percent"] = prog.Percent
		if prog.ImageTotalMiB > 0 {
			fields["install_image_done_mib"] = prog.ImageDoneMiB
			fields["install_image_total_mib"] = prog.ImageTotalMiB
		}
		if prog.ElapsedSec > 0 {
			fields["install_elapsed_sec"] = prog.ElapsedSec
		}
		if prog.GuestMemMiB > 0 {
			fields["guest_memory_mib"] = prog.GuestMemMiB
		}
		// An attempt counts as unfinished only when its process wrote to the log: right after
		// Start, before anything was written, there is nothing to run again.
		wrote := currentSerialSize(dir) > profile.Restore.LogOffset
		if !running && wrote && !prog.CompleteMarkerSeen && (prog.FailureReason == "" || prog.FailureReason == transferFailure) {
			fields["restore_retry_pending"] = true
		}
		errMsg := profile.Restore.LastError
		if prog.FailureReason == transferFailure {
			errMsg = transferFailure
		}
		if errMsg == "" && !running && wrote && !prog.CompleteMarkerSeen && !profile.Restore.UserStopped {
			if prog.FailureReason != "" {
				errMsg = prog.FailureReason
			} else {
				errMsg = errRestoreUnfinished.Error()
			}
		}
		if errMsg != "" {
			setInstallError(fields, errMsg)
		}
		return phase, ready, fields

	case profile.InstallState != nil && (profile.InstallState.Stage == InstallStageFirstBoot || profile.InstallState.Stage == InstallStageSetupAssistant):
		st := profile.InstallState
		prog, err := readInstallSerialFrom(dir, st.LogOffset, false, false, st.Stage)
		if prog.GuestMemMiB > 0 {
			fields["guest_memory_mib"] = prog.GuestMemMiB
		} else if gm := latestGuestMemoryMiB(dir); gm > 0 {
			fields["guest_memory_mib"] = gm
		}
		if err == nil && prog.DesktopOrLoginReady && prog.FailureReason == "" {
			phase = driver.PhaseNormal
			if running {
				ready = &trueVal
			}
			return phase, ready, fields
		}
		fields["install_stage"] = st.Stage
		fields["install_step_zh"] = prog.Summary.ZhCN
		fields["install_step_en"] = prog.Summary.EnUS
		if st.LastError != "" {
			setInstallError(fields, st.LastError)
		}
		if st.LastNotice != "" {
			fields["install_notice"] = st.LastNotice
		} else if !running && prog.WatchdogReset {
			fields["install_notice"] = "watchdog_reset"
		}
		// A visible Setup Assistant is ready for input but still protected.
		phase = driver.PhaseInstaller
		if running {
			ready = &falseVal
			if st.Stage == InstallStageSetupAssistant && prog.FrameReady {
				ready = &trueVal
				fields["setup_window_ready"] = true
			}
		}
		return phase, ready, fields

	default:
		if gm := latestGuestMemoryMiB(dir); gm > 0 {
			fields["guest_memory_mib"] = gm
		}
		// A RAW disk, a boot volume or old serial output cannot identify
		// this boot. Without a tracked stage, leave phase and readiness unknown.
		if profile.InstallState == nil || profile.InstallState.Stage != InstallStageReady {
			return "", nil, fields
		}
		phase = driver.PhaseNormal
		if running {
			ready = &trueVal
		}
		return phase, ready, fields
	}
}
