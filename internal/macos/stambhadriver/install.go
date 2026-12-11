package stambhadriver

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
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

const (
	stambhaInstallTool               = "bin/stela-dev.exe"
	stambhaMinRestoreFreeGB          = 86.0
	stockRestoreCompleteMarker       = "INSTALL protocol complete; restart into recoveryOS (Stela)"
	developmentRestoreCompleteMarker = "DEVELOPMENT INSTALL protocol complete; TSS enabled, FDR offline/unprovisioned; installed boot remains unqualified"
	restoreUnfinishedErrorText       = "ARM macOS system restore did not finish (the process exited or was reset while writing); start the VM again to run the restore from the beginning"
)

type restoreUnfinishedError struct{}

func (restoreUnfinishedError) Error() string {
	return restoreUnfinishedErrorText
}

var errRestoreUnfinished error = restoreUnfinishedError{}

type stambhaInstall struct {
	BootVolume         string `json:"boot_volume"`
	LogOffset          int64  `json:"log_offset"`
	Started            bool   `json:"started"`
	DevelopmentRestore bool   `json:"development_restore,omitempty"`
	StartedAt          string `json:"started_at,omitempty"`
	LastError          string `json:"last_error,omitempty"`
	UserStopped        bool   `json:"user_stopped,omitempty"`
}

type stambhaInstallReceipt struct {
	Build              string `json:"build"`
	Installer          string `json:"installer"`
	BootVolume         string `json:"boot_volume"`
	Disk               string `json:"disk"`
	DevelopmentRestore bool   `json:"development_restore"`
}

func checkRestoreDiskSpace(freeGB float64) error {
	if freeGB > 0 && freeGB < stambhaMinRestoreFreeGB {
		return fmt.Errorf("ARM macOS IPSW installation requires at least %.0f GB of free disk space in the data folder (%.1f GB available)", stambhaMinRestoreFreeGB, freeGB)
	}
	return nil
}

func (d *StambhaDriver) installRuntime() (rt.Installed, error) {
	cfg := d.config()
	inst, err := resolveStambhaRuntime(&cfg)
	if err != nil {
		return rt.Installed{}, err
	}
	tool := filepath.Join(inst.Dir, stambhaInstallTool)
	if info, err := os.Stat(tool); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return rt.Installed{}, errors.New("import an ARM64 runtime with IPSW installation support")
	}
	return inst, nil
}

func (d *StambhaDriver) validateRestoreSource(profile stambhaProfile) error {
	if profile.BootVolume != "" || profile.USBImage != "" || profile.Disk != "" || profile.StelaArgs != "" {
		return errors.New("choose an IPSW for a fresh installation or supply your own boot media and disk")
	}
	if !strings.EqualFold(filepath.Ext(profile.RestoreIPSW), ".ipsw") {
		return errors.New("select a macOS 27.2.1 IPSW file")
	}
	info, err := os.Stat(profile.RestoreIPSW)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return errors.New("the selected IPSW is not a readable file")
	}
	if info.Size() >= 1<<30 && d.config != nil {
		cfg := d.config()
		if cfg.DataRoot != "" {
			if err := checkRestoreDiskSpace(host.Inspect(cfg.DataRoot).FreeDiskGB); err != nil {
				return err
			}
		}
	}
	_, err = d.installRuntime()
	return err
}

func (d *StambhaDriver) prepareRestore(ctx context.Context, dir string, profile *stambhaProfile, stdout, stderr io.Writer) error {
	inst, err := d.installRuntime()
	if err != nil {
		return err
	}
	ipsw, err := filepath.Abs(profile.RestoreIPSW)
	if err != nil {
		return err
	}

	output := filepath.Join(dir, "install")
	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	args := []string{"hosted-install", "--ipsw", ipsw, "--efi", filepath.Join(inst.Dir, stambhaEFIPath), "--output", output}
	if profile.DevelopmentRestore {
		args = append(args, "--development-restore")
	}
	cmd := exec.CommandContext(ctx, filepath.Join(inst.Dir, stambhaInstallTool), args...)
	host.HideConsole(cmd)
	cfg := d.config()
	cmd.Dir = dir
	cmd.Env = applyStambhaEnv(rt.BuildChildEnv(&cfg, inst), filepath.Dir(filepath.Join(inst.Dir, stambhaQEMUPath)), stambhaProfile{}, "")
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("prepare ARM installation media (see the VM task log): %w", err)
	}

	raw, err := os.ReadFile(filepath.Join(output, "install.json"))
	if err != nil {
		return err
	}
	var installed stambhaInstallReceipt
	if err := json.Unmarshal(raw, &installed); err != nil {
		return err
	}
	if installed.Build != "26B131" || installed.Installer != "installer.raw" ||
		installed.BootVolume != "installed-boot" || installed.Disk != "system.raw" ||
		installed.DevelopmentRestore != profile.DevelopmentRestore {
		return errors.New("unexpected ARM macOS installation media")
	}

	profile.USBImage = filepath.Join(output, installed.Installer)
	profile.Disk = filepath.Join(output, installed.Disk)
	profile.MediaBus = "nvme"
	profile.Restore = &stambhaInstall{
		BootVolume:         filepath.Join(output, installed.BootVolume),
		DevelopmentRestore: profile.DevelopmentRestore,
	}
	profile.InstallState = nil
	profile.RestoreIPSW = ""
	profile.DevelopmentRestore = false
	return nil
}

// completeRestore admits only the terminal completion marker matching the
// persisted restore mode from the VM's current attempt. Its Preboot can then
// select recoveryOS or macOS without reattaching the installer or re-erasing
// the virtual disk.
func completeRestore(dir string, profile *stambhaProfile) error {
	if profile.Restore == nil || !profile.Restore.Started {
		return nil
	}
	log, err := os.Open(filepath.Join(dir, "serial.log"))
	if err != nil {
		return fmt.Errorf("read ARM macOS installation progress: %w", err)
	}
	defer log.Close()
	if _, err := log.Seek(profile.Restore.LogOffset, io.SeekStart); err != nil {
		return err
	}
	scanner := bufio.NewScanner(log)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	expectedMarker := stockRestoreCompleteMarker
	if profile.Restore.DevelopmentRestore {
		expectedMarker = developmentRestoreCompleteMarker
	}
	fdrDenied := false
	installRefused := false
	amrError := ""
	checkpointFail := ""
	markerSeen := false
	var hardFatal string
	for scanner.Scan() {
		line := cleanSerialLine(scanner.Text())
		if strings.Contains(line, "DeviceAuth get SCRT failed") {
			fdrDenied = true
		}
		if code := parseNonZeroAMRError(line); code != "" {
			amrError = code
		}
		if checkpointFail == "" {
			if code := parseCheckpointFailureCode(line); code != "" {
				checkpointFail = code
			}
		}
		if strings.HasPrefix(line, "STELA FATAL") || strings.Contains(line, "STELA FATAL") {
			hardFatal = "ARM firmware fatal error: " + line
		}
		if strings.HasPrefix(line, "INSTALL REFUSED") || strings.Contains(line, "INSTALL REFUSED") {
			installRefused = true
			hardFatal = "ARM macOS restore refused: " + line
		}
		if line == expectedMarker {
			markerSeen = true
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if !profile.Restore.DevelopmentRestore && !markerSeen {
		if fdrDenied {
			return errors.New(fdrDeniedErrorText)
		}
		if installRefused || amrError != "" {
			code := amrError
			if code == "" {
				code = checkpointFail
			}
			return errors.New(formatStockRestoreRefusedError(code))
		}
	}
	if hardFatal != "" {
		return errors.New(hardFatal)
	}
	if markerSeen {
		profile.BootVolume = profile.Restore.BootVolume
		profile.USBImage = ""
		profile.Restore = nil
		profile.RestoreIPSW = ""
		profile.DevelopmentRestore = false
		profile.GuestNet = true
		return driver.WriteVMRecord(dir, stambhaProfileName, profile)
	}
	return errRestoreUnfinished
}

func resetUnfinishedRestore(dir string, profile *stambhaProfile) error {
	if profile.Restore == nil {
		return nil
	}
	profile.Restore.LogOffset = 0
	profile.Restore.Started = false
	profile.Restore.StartedAt = ""
	profile.Restore.LastError = ""
	profile.Restore.UserStopped = false
	return driver.WriteVMRecord(dir, stambhaProfileName, profile)
}

func beginRestore(dir string, profile *stambhaProfile) error {
	f, err := os.Open(filepath.Join(dir, "serial.log"))
	if err == nil {
		end, seekErr := f.Seek(0, io.SeekEnd)
		_ = f.Close()
		if seekErr != nil {
			return seekErr
		}
		profile.Restore.LogOffset = end
	} else if errors.Is(err, os.ErrNotExist) {
		profile.Restore.LogOffset = 0
	} else {
		return err
	}
	profile.Restore.Started = true
	profile.Restore.StartedAt = time.Now().UTC().Format(time.RFC3339)
	profile.Restore.LastError = ""
	profile.Restore.UserStopped = false
	return driver.WriteVMRecord(dir, stambhaProfileName, profile)
}
