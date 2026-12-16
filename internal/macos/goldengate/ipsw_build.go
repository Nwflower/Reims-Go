package goldengate

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/qmp"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

func validateIPSWFile(ipswPath string) error {
	p := strings.TrimSpace(ipswPath)
	if p == "" || !strings.EqualFold(filepath.Ext(p), ".ipsw") {
		return errors.New("select a valid macOS .ipsw restore image")
	}
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("IPSW file is not readable: %s", p)
	}
	r, err := zip.OpenReader(p)
	if err != nil {
		return fmt.Errorf("invalid IPSW archive: %w", err)
	}
	defer r.Close()
	for _, f := range r.File {
		if f.Name == "Restore.plist" || f.Name == "BuildManifest.plist" {
			return nil
		}
	}
	return errors.New("IPSW archive is missing Restore.plist and BuildManifest.plist")
}

func resolveOVMFPair(engineDir string) (codePath, varsPath string, err error) {
	candidates := [][2]string{
		{filepath.Join(engineDir, "share", "qemu", "edk2-x86_64-code.fd"), filepath.Join(engineDir, "share", "qemu", "edk2-i386-vars.fd")},
		{filepath.Join(engineDir, "share", "edk2-x86_64-code.fd"), filepath.Join(engineDir, "share", "edk2-i386-vars.fd")},
		{filepath.Join(engineDir, "firmware", "OVMF_CODE.fd"), filepath.Join(engineDir, "firmware", "OVMF_VARS.fd")},
	}
	for _, pair := range candidates {
		cInfo, cErr := os.Stat(pair[0])
		vInfo, vErr := os.Stat(pair[1])
		if cErr == nil && vErr == nil && cInfo.Mode().IsRegular() && vInfo.Mode().IsRegular() {
			return pair[0], pair[1], nil
		}
	}
	return "", "", fmt.Errorf("could not locate OVMF firmware inside Golden Gate engine %s", engineDir)
}

func buildBootstrapScript(bridgePort int, authToken, pythonSHA, targetSerial, workSerial string) []byte {
	rep := strings.NewReplacer(
		"\r\n", "\n",
		"__BRIDGE_URL__", fmt.Sprintf("http://10.0.2.2:%d", bridgePort),
		"__BRIDGE_TOKEN__", authToken,
		"__PYTHON_SHA__", pythonSHA,
		"__TARGET_SERIAL__", targetSerial,
		"__WORK_SERIAL__", workSerial,
	)
	return []byte(rep.Replace(recoveryBootstrapTemplate))
}

func runQEMUImg(ctx context.Context, cfg *config.Config, eng rt.Installed, qemuImg string, args ...string) error {
	cmd := exec.CommandContext(ctx, qemuImg, args...)
	host.HideConsole(cmd)
	cmd.Env = rt.BuildChildEnv(cfg, eng)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("qemu-img %v: %w (%s)", args, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func parsePPM(raw []byte) (w, h int, rgb []byte, ok bool) {
	idx := 0
	readTok := func() (string, bool) {
		for idx < len(raw) {
			b := raw[idx]
			if b == '#' {
				for idx < len(raw) && raw[idx] != '\n' {
					idx++
				}
				continue
			}
			if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
				idx++
				continue
			}
			break
		}
		if idx >= len(raw) {
			return "", false
		}
		start := idx
		for idx < len(raw) && raw[idx] != ' ' && raw[idx] != '\t' && raw[idx] != '\r' && raw[idx] != '\n' {
			idx++
		}
		return string(raw[start:idx]), true
	}
	magic, ok1 := readTok()
	wStr, ok2 := readTok()
	hStr, ok3 := readTok()
	maxStr, ok4 := readTok()
	if !ok1 || !ok2 || !ok3 || !ok4 || magic != "P6" {
		return 0, 0, nil, false
	}
	w, err1 := strconv.Atoi(wStr)
	h, err2 := strconv.Atoi(hStr)
	maxVal, err3 := strconv.Atoi(maxStr)
	if err1 != nil || err2 != nil || err3 != nil || w <= 0 || h <= 0 || maxVal != 255 {
		return 0, 0, nil, false
	}
	if idx < len(raw) && (raw[idx] == ' ' || raw[idx] == '\t' || raw[idx] == '\r' || raw[idx] == '\n') {
		idx++
	}
	need := w * h * 3
	if len(raw)-idx < need {
		return 0, 0, nil, false
	}
	return w, h, raw[idx : idx+need], true
}

// ppmHasRecoveryMenubar detects light-mode or Tahoe dark-mode macOS Recovery GUI frames.
func ppmHasRecoveryMenubar(raw []byte) (w, h int, ready bool) {
	w, h, px, ok := parsePPM(raw)
	if !ok || w < 640 || h < 480 {
		return 0, 0, false
	}
	xLimit := min(w-80, 600)
	var barSum, bodySum, count int
	for x := 80; x < xLimit; x += 8 {
		off := (10*w + x) * 3
		off2 := (60*w + x) * 3
		barSum += (int(px[off]) + int(px[off+1]) + int(px[off+2])) / 3
		bodySum += (int(px[off2]) + int(px[off2+1]) + int(px[off2+2])) / 3
		count++
	}
	if count > 0 {
		avgBar := float64(barSum) / float64(count)
		avgBody := float64(bodySum) / float64(count)
		if avgBar > 150 && (avgBar-avgBody) > 25 {
			return w, h, true
		}
	}

	midMin, midMax := 255, 0
	midLimit := min(w-80, 700)
	var midCount int
	for x := 420; x < midLimit; x += 8 {
		off := (14*w + x) * 3
		luma := (int(px[off]) + int(px[off+1]) + int(px[off+2])) / 3
		if luma < midMin {
			midMin = luma
		}
		if luma > midMax {
			midMax = luma
		}
		midCount++
	}
	if midCount == 0 || midMin < 12 || midMax > 75 || (midMax-midMin) >= 20 {
		return w, h, false
	}
	var barBright, barDark int
	leftLimit := min(w, 360)
	for y := 8; y < 22; y++ {
		row := y * w
		for x := 16; x < leftLimit; x++ {
			off := (row + x) * 3
			luma := (int(px[off]) + int(px[off+1]) + int(px[off+2])) / 3
			if luma > 165 {
				barBright++
			} else if luma < 75 {
				barDark++
			}
		}
	}
	return w, h, barBright >= 250 && barDark >= 1500
}

func driveRecoveryTerminal(ctx context.Context, conn *qmp.Conn, srv *ipswBridgeServer, scrPPM, failPPM string, procExited <-chan error, logf func(string, ...any)) error {
	deadline := time.Now().Add(8 * time.Minute)
	screenW, screenH := 1280, 800
	uiReady := false
	sentLangRet := false

	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-procExited:
			return fmt.Errorf("Recovery QEMU exited before UI became ready: %w", err)
		default:
		}
		if _, err := conn.Screendump(scrPPM); err == nil {
			if raw, err := os.ReadFile(scrPPM); err == nil {
				if w, h, ok := ppmHasRecoveryMenubar(raw); ok {
					screenW, screenH = w, h
					uiReady = true
					break
				}
			}
		}
		if !sentLangRet && time.Now().After(deadline.Add(-5*time.Minute)) {
			_ = qmp.PressKeys(conn, "ret")
			_ = qmp.ReleaseInputs(conn, []string{"ret"}, nil)
			sentLangRet = true
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	if !uiReady {
		if failPPM != "" {
			_, _ = conn.Screendump(failPPM)
		}
		return errors.New("macOS Recovery UI did not become ready within 8 minutes")
	}

	if logf != nil {
		logf("[29%%] Recovery UI detected (%dx%d); opening Recovery Terminal...", screenW, screenH)
	}
	time.Sleep(3 * time.Second)

	click := func(x, y int) {
		_ = qmp.MouseButtonAt(conn, x, y, screenW, screenH, "left", true)
		time.Sleep(80 * time.Millisecond)
		_ = qmp.MouseButtonAt(conn, x, y, screenW, screenH, "left", false)
	}
	typeCmd := func(s string) error {
		strokes, err := qmp.Strokes(s)
		if err != nil {
			return err
		}
		return qmp.TypeStrokes(ctx, conn, strokes, 35*time.Millisecond, 55*time.Millisecond, nil)
	}

	fetchCmd := fmt.Sprintf("curl -fsSL http://10.0.2.2:%d/t/%s/bootstrap.sh -o /tmp/b.sh\n", srv.port, srv.authToken)
	for attempt := 1; attempt <= 3; attempt++ {
		if logf != nil {
			logf("Opening Recovery Terminal (attempt %d/3)...", attempt)
		}
		if attempt == 2 {
			// Dismiss Language Chooser if Recovery stopped there before showing Utilities.
			_ = qmp.PressKeys(conn, "ret")
			_ = qmp.ReleaseInputs(conn, []string{"ret"}, nil)
			time.Sleep(4 * time.Second)
		}
		click(242, 16)
		time.Sleep(1500 * time.Millisecond)
		if err := typeCmd("ter\n"); err != nil {
			return err
		}
		time.Sleep(3 * time.Second)
		click(screenW/2, screenH/2)
		time.Sleep(600 * time.Millisecond)
		if err := typeCmd(fetchCmd); err != nil {
			return err
		}
		time.Sleep(1500 * time.Millisecond)
		if err := typeCmd("bash /tmp/b.sh\n"); err != nil {
			return err
		}
		select {
		case <-srv.activeCh:
			if logf != nil {
				logf("[30%%] Recovery Terminal connected to host bridge.")
			}
			return nil
		case failMsg := <-srv.failCh:
			return fmt.Errorf("Golden Gate Recovery builder failed: %s", failMsg)
		case err := <-procExited:
			return fmt.Errorf("Recovery QEMU exited during Terminal bootstrap: %w", err)
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(45 * time.Second):
		}
	}
	if failPPM != "" {
		_, _ = conn.Screendump(failPPM)
	}
	return errors.New("Recovery Terminal did not contact host HTTP bridge after 3 attempts")
}

func buildRecoveryQEMUArgs(ovmfCode, recVars, recImg, workDisk, outDisk, serialLog, smcOSK string, buildVCPUs, qmpPort int) []string {
	args := []string{
		"-L", filepath.ToSlash(filepath.Dir(ovmfCode)),
		"-accel", "whpx,hyperv=off",
		"-machine", "q35,memory-backend=ram,max-ram-below-4g=1G",
		"-object", "memory-backend-ram,id=ram,size=8192M",
		"-cpu", staticCPUModel,
		"-smp", fmt.Sprintf("%d,sockets=1,cores=%d,threads=1", buildVCPUs, buildVCPUs),
		"-global", "ICH9-LPC.acpi-pci-hotplug-with-bridge-support=off",
		"-global", "ICH9-LPC.disable_s3=1",
		"-global", "ICH9-LPC.disable_s4=1",
	}
	if osk := strings.TrimSpace(smcOSK); osk != "" {
		args = append(args, "-device", "isa-applesmc,osk="+strings.ReplaceAll(osk, ",", ",,"))
	}
	return append(args,
		"-drive", "if=pflash,format=raw,readonly=on,file="+qemuOptPath(ovmfCode),
		"-drive", "if=pflash,format=raw,file="+qemuOptPath(recVars),
		"-smbios", "type=2",
		"-device", "ich9-ahci,id=sata,addr=0x2",
		"-drive", "id=recov,if=none,format=raw,snapshot=on,file="+qemuOptPath(recImg),
		"-device", "ide-hd,bus=sata.2,drive=recov,bootindex=1",
		"-device", "qemu-xhci,id=xhci,addr=0x5,p2=8,p3=6,conditional-intr-mapping=on",
		"-device", "usb-kbd,id=kbd,bus=xhci.0",
		"-device", "usb-tablet,id=tablet,bus=xhci.0",
		"-drive", "id=ggwork,if=none,format=qcow2,cache=writeback,discard=unmap,file="+qemuOptPath(workDisk),
		"-device", "nvme,drive=ggwork,serial=GGWORK01",
		"-drive", "id=ggtarget,if=none,format=qcow2,cache=writeback,discard=unmap,file="+qemuOptPath(outDisk),
		"-device", "nvme,drive=ggtarget,serial=GGTARGET01",
		"-netdev", "user,id=net0",
		"-device", "virtio-net-pci,netdev=net0",
		"-vga", "std",
		"-display", "none",
		"-serial", "file:"+qemuOptPath(serialLog),
		"-qmp", fmt.Sprintf("tcp:127.0.0.1:%d,server=on,wait=off", qmpPort),
	)
}

func runIPSWBuild(ctx context.Context, cfg config.Config, vmDir string, profile *ggProfile, ipswPath string, diskGiB int, stdout io.Writer) (buildErr error) {
	var buildLog *os.File
	if strings.TrimSpace(cfg.DataRoot) != "" {
		logDir := filepath.Join(cfg.DataRoot, "logs")
		if os.MkdirAll(logDir, 0o755) == nil {
			logPath := filepath.Join(logDir, "goldengate-"+filepath.Base(vmDir)+"-build.log")
			if f, err := os.Create(logPath); err == nil {
				buildLog = f
				defer func() {
					if buildErr != nil {
						_, _ = fmt.Fprintf(buildLog, "%s ERROR: %v\n", time.Now().Format(time.RFC3339), buildErr)
					}
					_ = buildLog.Close()
				}()
			}
		}
	}
	logf := func(format string, args ...any) {
		line := fmt.Sprintf(format, args...)
		if buildLog != nil {
			_, _ = fmt.Fprintf(buildLog, "%s %s\n", time.Now().Format(time.RFC3339), line)
		}
		if stdout != nil {
			_, _ = fmt.Fprintln(stdout, line)
		}
	}
	workDir, splitWork, err := chooseIPSWWorkDir(vmDir, []string{os.TempDir(), cfg.TempDir()}, func(dir string) float64 {
		return host.Inspect(dir).FreeDiskGB
	})
	if err != nil {
		return err
	}
	if splitWork {
		logf("Using %s for temporary build workspace so %s only stores the final VM disk.", workDir, vmDir)
	}
	ipswAbs, err := filepath.Abs(ipswPath)
	if err != nil {
		return err
	}
	if err := validateIPSWFile(ipswAbs); err != nil {
		return err
	}
	eng, err := ResolveRuntime(&cfg)
	if err != nil {
		logf("[5%%] Installing Golden Gate engine (%s)...", pinnedEngineTag)
		eng, err = DownloadAndInstallEngine(ctx, &cfg, func(msg string) {
			logf("[8%%] %s", msg)
		}, nil)
		if err != nil {
			return err
		}
	}
	ovmfCode, ovmfVarsTpl, err := resolveOVMFPair(eng.Dir)
	if err != nil {
		return err
	}
	qemuExe := filepath.Join(eng.Dir, "bin", "qemu-system-x86_64.exe")
	qemuImg := filepath.Join(eng.Dir, "bin", "qemu-img.exe")
	cacheDir := filepath.Join(cfg.XDGDataDir(), "goldengate", "cache")
	client := newDownloadClient()

	logf("[12%%] Downloading and verifying GoldenGateKit (%s)...", pinnedEngineTag)
	kitTgz, err := ensurePinnedFile(ctx, client, cacheDir, pinnedKit, nil)
	if err != nil {
		return err
	}

	routes := map[string]string{
		"/source.ipsw":                ipswAbs,
		"/sha256/" + pinnedIPSWSHA:    ipswAbs,
		"/GoldenGateKit-macos.tar.gz": kitTgz,
	}
	for i, pkg := range pinnedMirrorPackages {
		logf("[%d%%] Caching %s...", 14+(i*6)/max(len(pinnedMirrorPackages), 1), pkg.Name)
		p, err := ensurePinnedFile(ctx, client, cacheDir, pkg, nil)
		if err != nil {
			return err
		}
		routes["/sha256/"+strings.ToLower(pkg.SHA256)] = p
	}
	proxySHAs := map[string]string{
		strings.ToLower(pinnedDonorKDKSHA):  pinnedDonorKDKURL,
		strings.ToLower(pinnedDonorInstSHA): pinnedDonorInstURL,
	}

	_ = os.RemoveAll(workDir)
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(workDir)

	recImg, err := prepareRecoveryBootImage(ctx, cacheDir, workDir, func(msg string) { logf("[22%%] %s", msg) })
	if err != nil {
		return err
	}

	disksDir := filepath.Join(vmDir, "disks")
	fwDir := filepath.Join(vmDir, "firmware")
	for _, d := range []string{disksDir, fwDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	outDisk := filepath.Join(disksDir, "current.qcow2")
	profile.ActiveDisk = outDisk
	logf("[25%%] Creating %d GiB flat system disk...", diskGiB)
	if err := runQEMUImg(ctx, &cfg, eng, qemuImg, "create", "-f", "qcow2", "-o", "lazy_refcounts=on", outDisk, fmt.Sprintf("%dG", diskGiB)); err != nil {
		return err
	}
	workDisk := filepath.Join(workDir, "gg-work.qcow2")
	if err := runQEMUImg(ctx, &cfg, eng, qemuImg, "create", "-f", "qcow2", "-o", "lazy_refcounts=on", workDisk, "91500M"); err != nil {
		return err
	}
	recVars := filepath.Join(workDir, "rec-vars.fd")
	if err := copyRegularFile(ovmfVarsTpl, recVars); err != nil {
		return err
	}

	uploadTgz := filepath.Join(workDir, "gg-oc.tar.gz")
	memRoutes := map[string][]byte{
		"/guest_assemble_driver.py": bytes.Clone(guestAssembleDriverPy),
		"/rgfx_pointer_fix.py":      bytes.Clone(rgfxPointerFixPy),
		"/guest-tools-agent.py":     bytes.Clone(guestToolsAgentPy),
	}
	srv, err := startIPSWBridgeServer(
		routes,
		memRoutes,
		proxySHAs,
		uploadTgz,
		func(port int, token string) []byte {
			return buildBootstrapScript(port, token, strings.ToLower(pinnedPythonX8664.SHA256), "GGTARGET01", "GGWORK01")
		},
		func(pct int, msg string) {
			logf("[%d%%] %s", pct, msg)
		},
	)
	if err != nil {
		return err
	}
	defer srv.Close()

	qmpPort, err := allocateFreeLocalPort()
	if err != nil {
		return err
	}
	buildVCPUs := recoveryBuildVCPUs(runtime.NumCPU())
	serialLog := filepath.Join(workDir, "recovery-serial.log")
	scrPPM := filepath.Join(workDir, "rec-screen.ppm")
	qemuArgs := buildRecoveryQEMUArgs(ovmfCode, recVars, recImg, workDisk, outDisk, serialLog, profile.SMCOSK, buildVCPUs, qmpPort)

	logf("[28%%] Booting Zero-Donor macOS Recovery builder (%d vCPUs)...", buildVCPUs)
	qCtx, qCancel := context.WithTimeout(ctx, 4*time.Hour)
	defer qCancel()
	cmd := exec.CommandContext(qCtx, qemuExe, qemuArgs...)
	host.HideConsole(cmd)
	cmd.Env = rt.BuildChildEnv(&cfg, eng)
	stderrPath := filepath.Join(workDir, "recovery-qemu.stderr.log")
	stderrF, err := os.Create(stderrPath)
	if err != nil {
		return err
	}
	cmd.Stderr = stderrF
	if err := cmd.Start(); err != nil {
		_ = stderrF.Close()
		return fmt.Errorf("start Recovery QEMU: %w", err)
	}
	if cmd.Process != nil {
		if line, _ := vmstart.ApplyVMAffinity(cfg.Locale, host.Inspect(vmDir), vmDir, cfg.AutoPinPCores, cmd.Process.Pid, buildVCPUs, false); line != "" {
			logf("%s", line)
		}
	}
	procExited := make(chan error, 1)
	procDone := make(chan struct{})
	go func() {
		procExited <- cmd.Wait()
		close(procDone)
		_ = stderrF.Close()
	}()
	defer func() {
		qCancel()
		select {
		case <-procDone:
		case <-time.After(10 * time.Second):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			<-procDone
		}
	}()

	var conn *qmp.Conn
	qmpDeadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(qmpDeadline) {
		c, derr := qmp.Dial(qCtx, "tcp", fmt.Sprintf("127.0.0.1:%d", qmpPort))
		if derr == nil {
			conn = c
			break
		}
		select {
		case err := <-procExited:
			tail, _ := os.ReadFile(stderrPath)
			return fmt.Errorf("Recovery QEMU exited before QMP opened (%w): %s", err, strings.TrimSpace(string(tail)))
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	if conn == nil {
		return errors.New("timed out waiting for Recovery QEMU QMP port")
	}

	failPPM := ""
	if strings.TrimSpace(cfg.DataRoot) != "" {
		failPPM = filepath.Join(cfg.DataRoot, "logs", "goldengate-"+filepath.Base(vmDir)+"-recovery-fail.ppm")
	}
	err = driveRecoveryTerminal(qCtx, conn, srv, scrPPM, failPPM, procExited, logf)
	_ = conn.Close()
	if err != nil {
		return err
	}

	if err := waitIPSWBuildCompletion(qCtx, qmpPort, vmDir, workDir, srv, procExited); err != nil {
		return err
	}

	if connShutdown, serr := qmp.Dial(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", qmpPort)); serr == nil {
		_ = connShutdown.Execute("quit", nil)
		_ = connShutdown.Close()
	}
	select {
	case <-procDone:
	case <-time.After(15 * time.Second):
	}

	logf("[94%%] Building OpenCore EFI boot image...")
	ocBundleDir := filepath.Join(workDir, "oc-bundle")
	if err := unpackTarGz(uploadTgz, ocBundleDir); err != nil {
		return fmt.Errorf("unpack uploaded OpenCore bundle: %w", err)
	}
	ocZip := routes["/sha256/"+strings.ToLower(pinnedOpenCore108.SHA256)]
	if ocZip == "" {
		if ocZip, err = ensurePinnedFile(ctx, client, cacheDir, pinnedOpenCore108, nil); err != nil {
			return err
		}
	}
	vsmcZip := routes["/sha256/"+strings.ToLower(pinnedVirtualSMC.SHA256)]
	ocImg, err := buildFinalOpenCoreImage(ocZip, vsmcZip, ocBundleDir, fwDir, profile.MAC, profile.Resolution)
	if err != nil {
		return err
	}
	profile.OpenCore = ocImg
	dstCode := filepath.Join(fwDir, "OVMF_CODE.fd")
	profile.FirmwareCode = dstCode
	if err := copyRegularFile(ovmfCode, dstCode); err != nil {
		return err
	}
	dstVars := filepath.Join(fwDir, "OVMF_VARS.fd")
	profile.FirmwareVars = dstVars
	if err := copyRegularFile(ovmfVarsTpl, dstVars); err != nil {
		return err
	}

	profile.Adopted = false
	profile.ImportMode = "ipsw"
	logf("[100%%] Golden Gate VM build complete.")
	return nil
}
