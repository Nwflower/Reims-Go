package goldengate

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/loginshutdown"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/qmp"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

func allocateFreeLocalPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func ggSocketPath(vmDir string, cfg config.Config) (string, error) {
	const maxSocketBytes = 103
	if sock := qmp.SocketPath(vmDir); len(sock) <= maxSocketBytes {
		return sock, nil
	}
	hash := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(vmDir))))
	name := fmt.Sprintf("gg-%x.qmp", hash[:8])
	candidates := []string{cfg.TempDir()}
	if cache, err := os.UserCacheDir(); err == nil && cache != "" {
		candidates = append(candidates, cache)
	}
	for _, root := range candidates {
		if root == "" || !filepath.IsAbs(root) {
			continue
		}
		cand := filepath.Join(root, "reims-q", name)
		if len(cand) <= maxSocketBytes {
			return cand, nil
		}
	}
	return "", errors.New("no local folder has a short enough path for the Golden Gate QMP socket")
}

func qemuOptPath(p string) string {
	return reims.EscapeQEMUOptPath(filepath.ToSlash(p))
}

func buildQEMUArgs(eng rt.Installed, vmDir, qmpSock string, p ggProfile, sshPort int, toolsISO, guestToolsImg string) []string {
	shareQEMU := filepath.Join(eng.Dir, "share", "qemu")
	romPath := filepath.Join(eng.Dir, "share", "reims", "ReimsGraphics.rom")
	serialLog := filepath.Join(vmDir, "serial.log")
	audio := strings.TrimSpace(p.Audio)
	if audio == "" {
		audio = "dsound"
	}
	cpuModel := strings.TrimSpace(p.CPUModel)
	if cpuModel == "" {
		cpuModel = staticCPUModel
	}
	gfx := fmt.Sprintf(
		"reims-graphics-pci,id=gfx,bus=pcie.0,addr=0x4,displays=1,resolution=%s,romfile=%s",
		p.Resolution, qemuOptPath(romPath),
	)
	args := []string{
		"-L", filepath.ToSlash(shareQEMU),
		"-name", "reims-golden-gate",
		"-machine", "q35,memory-backend=ram,max-ram-below-4g=1G",
		"-accel", "whpx,hyperv=off",
		"-cpu", cpuModel,
		"-smp", fmt.Sprintf("%d,sockets=1,cores=%d,threads=1", p.CPUs, p.CPUs),
		"-m", strconv.Itoa(p.MemoryMiB) + "M",
		"-object", fmt.Sprintf("memory-backend-ram,id=ram,size=%dM,share=on", p.MemoryMiB),
		"-global", "ICH9-LPC.acpi-pci-hotplug-with-bridge-support=off",
		"-global", "ICH9-LPC.disable_s3=1",
		"-global", "ICH9-LPC.disable_s4=1",
		"-device", "pcie-root-port,bus=pcie.0,addr=0x1,slot=1,speed=16,width=32",
	}
	// Only attach QEMU's hardware AppleSMC when an explicit OSK is configured;
	// a bare isa-applesmc advertises QEMU's dummy key, causing VirtualSMC.kext
	// to disable itself and DSMOS to fail.
	if osk := strings.TrimSpace(p.SMCOSK); osk != "" {
		args = append(args, "-device", "isa-applesmc,osk="+strings.ReplaceAll(osk, ",", ",,"))
	}
	args = append(args,
		"-drive", "if=pflash,format=raw,readonly=on,file="+qemuOptPath(p.FirmwareCode),
		"-drive", "if=pflash,format=raw,file="+qemuOptPath(p.FirmwareVars),
		"-smbios", "type=2",
		"-device", "ich9-ahci,id=sata,addr=0x2",
		"-drive", "id=opencore,if=none,format=raw,snapshot=on,file="+qemuOptPath(p.OpenCore),
		"-device", "ide-hd,bus=sata.2,drive=opencore,bootindex=1",
		"-drive", "id=disk,if=none,format=qcow2,file="+qemuOptPath(p.ActiveDisk),
		"-device", "ide-hd,bus=sata.3,drive=disk,rotation_rate=1",
		"-netdev", fmt.Sprintf("user,id=net0,ipv6=off,hostfwd=tcp:127.0.0.1:%d-:22", sshPort),
		"-device", "virtio-net-pci,netdev=net0,id=net0,mac="+p.MAC+",addr=0x3",
		"-vga", "none",
		"-device", gfx,
		"-device", "qemu-xhci,id=xhci,addr=0x5,p2=8,p3=6,conditional-intr-mapping=on",
		"-device", "usb-kbd,id=kbd,bus=xhci.0",
		"-device", "usb-tablet,id=tablet,bus=xhci.0",
		"-audiodev", audio+",id=snd0,in.voices=0",
		"-device", "virtio-sound-pci,id=audio,audiodev=snd0,addr=0x7,streams=1,x-ascending-capabilities=on",
		"-display", "none",
		"-monitor", "none",
		"-serial", "file:"+qemuOptPath(serialLog),
		"-qmp", "unix:"+qemuOptPath(qmpSock)+",server=on,wait=off",
	)
	if strings.TrimSpace(toolsISO) != "" {
		args = append(args,
			"-drive", "id=tools,if=none,format=raw,media=cdrom,readonly=on,file="+qemuOptPath(toolsISO),
			"-device", "ide-cd,id=tools,bus=sata.5,drive=tools",
		)
	}
	if strings.TrimSpace(guestToolsImg) != "" {
		args = append(args,
			"-drive", "id=reimstools,if=none,format=raw,readonly=on,file="+qemuOptPath(guestToolsImg),
			"-device", "usb-storage,id=reimstools-dev,drive=reimstools,bus=xhci.0",
		)
	}
	return args
}

func checkDiskNotRunning(name, disk string, vms []driver.VMInfo) error {
	target, err := os.Stat(disk)
	if err != nil {
		return err
	}
	for _, vm := range vms {
		if strings.EqualFold(vm.Name, name) || (vm.State != "running" && vm.State != "broken") || vm.DiskPath == "" {
			continue
		}
		if other, statErr := os.Stat(vm.DiskPath); statErr == nil && os.SameFile(target, other) {
			return fmt.Errorf("Golden Gate VM %q may still be using disk %s", vm.Name, disk)
		}
		if samePathFold(disk, vm.DiskPath) {
			return fmt.Errorf("Golden Gate VM %q may still be using disk %s", vm.Name, disk)
		}
	}
	return nil
}

func (d *GoldenGateDriver) Start(ctx context.Context, req driver.StartRequest) (driver.StartResult, error) {
	name, stdout := req.Ref.Name, req.Stdout
	err := d.withVM(name, func(dir string, proc ggProcess) error {
		if proc.PID != 0 {
			return fmt.Errorf("%s is already running", name)
		}
		p, err := readGGProfile(dir)
		if err != nil {
			return err
		}
		if err := validateProfileMedia(p); err != nil {
			return err
		}
		if p.Adopted && !p.OverlayMode {
			if err := checkExternalRuntimeStopped(p.SourceDir); err != nil {
				return err
			}
		}
		cfg := d.config()
		rep := host.Inspect(cfg.DataRoot)
		if rep.WHPX != host.WHPXReady {
			return errors.New(i18n.T(cfg.Locale, "err.whpx_"+string(rep.WHPX)))
		}
		memGB := float64(p.MemoryMiB) / 1024
		if available, ok := host.CommitAvailGB(); ok && memGB+host.StartMarginGB > available {
			suggested := host.RecommendedMemoryGB(rep)
			return errors.New(i18n.T(cfg.Locale, "err.commit_memory", memGB, available, suggested))
		}
		eng, err := ResolveRuntime(&cfg)
		if err != nil {
			return err
		}
		releaseDisk, err := filelock.AcquireTimeout(ctx, filepath.Join(filepath.Dir(dir), ".disk-start.lock"), 30*time.Second, 0)
		if err != nil {
			return err
		}
		defer releaseDisk()
		vms, err := d.List(ctx)
		if err != nil {
			return err
		}
		if err := checkDiskNotRunning(name, p.ActiveDisk, vms); err != nil {
			return err
		}
		sock, err := ggSocketPath(dir, cfg)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
			return err
		}
		if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		sshPort, err := allocateFreeLocalPort()
		if err != nil {
			return fmt.Errorf("allocate SSH host port: %w", err)
		}
		toolsISO := strings.TrimSpace(p.ToolsISO)
		guestToolsImg, gtWarn := d.prepareGuestToolsForStart(dir, name, p.mountGuestToolsDisk())
		if gtWarn != "" && stdout != nil {
			fmt.Fprintln(stdout, gtWarn)
		} else if guestToolsImg != "" && stdout != nil {
			fmt.Fprintf(stdout, "Attached Guest Tools disk (REIMSTOOLS: %s)\n", guestToolsImg)
		}
		gpuSel := resolveGPUSelection(rep, p.GPU)
		if p.AMDUnifiedLayer && strings.EqualFold(gpuSel.TargetVendor, "1002") {
			layerDir, layerErr := ensureAMDUnifiedLayer(ctx, &cfg, p.SourceDir)
			if layerErr != nil {
				if stdout != nil {
					fmt.Fprintf(stdout, "Warning: AMD unified Vulkan layer unavailable (%v); continuing without unified-memory layer\n", layerErr)
				}
			} else {
				gpuSel.LayerDir = layerDir
			}
		}
		qemuExe := filepath.Join(eng.Dir, "bin", "qemu-system-x86_64.exe")
		binDir := filepath.Dir(qemuExe)
		args := buildQEMUArgs(eng, dir, sock, p, sshPort, toolsISO, guestToolsImg)
		env := buildLaunchEnv(rt.BuildChildEnv(&cfg, eng), binDir, gpuSel, p.AMDUnifiedLayer)

		cmd := exec.Command(qemuExe, args...)
		cmd.Dir, cmd.Env = dir, env
		logFile, err := os.OpenFile(filepath.Join(dir, "qemu.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return err
		}
		defer logFile.Close()
		cmd.Stdout, cmd.Stderr = logFile, logFile

		p.LastSSHPort = sshPort
		_ = driver.WriteVMRecord(dir, profileFile, p)

		pid, err := ggStartProcess(cmd, dir)
		if err != nil {
			return err
		}
		if line, _ := vmstart.ApplyVMAffinity(cfg.Locale, rep, dir, cfg.AutoPinPCores, pid, p.CPUs, false); line != "" && stdout != nil {
			fmt.Fprintln(stdout, line)
		}
		if err := waitGGQMP(ctx, dir, sock, pid); err != nil {
			if live, probeErr := ggLiveProcess(dir); probeErr == nil && live.PID == pid {
				err = errors.Join(err, live.kill())
			}
			return fmt.Errorf("Golden Gate QEMU did not start: %w (see %s)", err, filepath.Join(dir, "qemu.log"))
		}
		if stdout != nil {
			fmt.Fprintf(stdout, "Started %s (PID %d, SSH 127.0.0.1:%d)\n", name, pid, sshPort)
		}
		return nil
	})
	return driver.StartResult{}, err
}

func waitGGQMP(ctx context.Context, dir, sock string, pid int) error {
	wait, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	poll := time.NewTicker(100 * time.Millisecond)
	defer poll.Stop()
	for {
		proc, err := ggLiveProcess(dir)
		if err != nil {
			return err
		}
		if proc.PID != pid {
			return errors.New("the QEMU process exited before QMP became ready")
		}
		conn, err := qmp.Dial(wait, "unix", sock)
		if err == nil {
			return conn.Close()
		}
		select {
		case <-wait.Done():
			return fmt.Errorf("%w: %v", wait.Err(), err)
		case <-poll.C:
		}
	}
}

func (d *GoldenGateDriver) Stop(ctx context.Context, name string, force bool, _, _ io.Writer) error {
	return d.withVM(name, func(dir string, proc ggProcess) error {
		if proc.PID == 0 {
			return nil
		}
		cfg := d.config()
		sock, err := ggSocketPath(dir, cfg)
		if err != nil {
			return err
		}
		if force {
			if conn, err := qmp.Dial(ctx, "unix", sock); err == nil {
				_ = conn.Execute("quit", nil)
				_ = conn.Close()
				waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				err := host.WaitProcessExit(waitCtx, uint32(proc.PID), "qemu-system-x86_64.exe")
				cancel()
				if err == nil {
					return nil
				}
			}
			return proc.kill()
		}
		conn, err := qmp.Dial(ctx, "unix", sock)
		if err != nil {
			return err
		}
		handled, shutErr := loginshutdown.Request(ctx, conn, d.images, "reims-gg-shutdown-")
		if !handled && shutErr == nil {
			shutErr = requestGoldenGateShutdown(ctx, conn, 650*time.Millisecond, 1500*time.Millisecond)
		}
		_ = conn.Close()
		if shutErr != nil {
			return shutErr
		}
		waitCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		err = host.WaitProcessExit(waitCtx, uint32(proc.PID), "qemu-system-x86_64.exe")
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("macOS did not finish shutting down within 90s (%w)", err)
		}
		return err
	})
}

func waitShutdownDelay(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func requestGoldenGateShutdown(ctx context.Context, conn qmp.Executor, beforePulse, afterPulse time.Duration) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Hold Control+Option+Command across the ACPI power pulse so macOS initiates
	// an immediate orderly shutdown instead of popping a confirmation prompt or idling.
	keys := []string{"ctrl", "alt", "meta_l"}
	defer func() { err = errors.Join(err, qmp.ReleaseInputs(conn, keys, nil)) }()
	if err := qmp.PressKeys(conn, keys...); err != nil {
		return err
	}
	if err := waitShutdownDelay(ctx, beforePulse); err != nil {
		return err
	}
	if err := conn.Execute("system_powerdown", nil); err != nil {
		return err
	}
	return waitShutdownDelay(ctx, afterPulse)
}
