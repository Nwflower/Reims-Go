package app

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/cli"
	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/Nwflower/reims-go/internal/goldengate"
	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

type GoldenGateStatus struct {
	Supported          bool                `json:"supported"`
	Reason             string              `json:"reason"`
	Build              string              `json:"build"`
	MacOSVersion       string              `json:"macOSVersion"`
	DonorBuild         string              `json:"donorBuild"`
	MinTargetDiskGiB   int                 `json:"minTargetDiskGiB"`
	MinBuildFreeGiB    int                 `json:"minBuildFreeGiB"`
	RuntimeCommit      string              `json:"runtimeCommit"`
	PrebuiltKextsDir   string              `json:"prebuiltKextsDir"`
	PrebuiltKextsReady bool                `json:"prebuiltKextsReady"`
	StoppedDonorVMs    []string            `json:"stoppedDonorVMs"`
	Manifest           goldengate.Manifest `json:"manifest"`
}

func (s GoldenGateStatus) String() string {
	if !s.Supported {
		return fmt.Sprintf("macOS %s (%s) unavailable: %s", s.MacOSVersion, s.Build, s.Reason)
	}
	return fmt.Sprintf("macOS %s (%s) experimental, runtime %s, Reims kexts ready: %t, stopped donors: %s",
		s.MacOSVersion, s.Build, s.RuntimeCommit, s.PrebuiltKextsReady, strings.Join(s.StoppedDonorVMs, ", "))
}

type goldenGateHooks struct {
	ctx      context.Context
	log      func(string)
	start    func(string) error
	assemble func(context.Context, goldenGateSession) error
	lookPath func(string) (string, error)
}

func init() {
	cli.RegisterGoldenGateBackend(func(cfg *config.Config, ctx context.Context, log func(string), start func(string) error) cli.GoldenGateBackend {
		a := &App{cfg: cfg, goldenGate: goldenGateHooks{ctx: ctx, log: log, start: start}}
		return cli.GoldenGateBackend{
			Status:  func() (fmt.Stringer, error) { return a.GoldenGateStatus() },
			Inspect: a.InspectGoldenGateIPSW,
			Import:  a.ImportGoldenGateVM,
			Build:   a.BuildGoldenGateVM,
		}
	})
}

func (a *App) goldenGateConfig() config.Config {
	a.mu.Lock()
	defer a.mu.Unlock()
	return *a.cfg
}

func (a *App) goldenGateContext() context.Context {
	if a.goldenGate.ctx != nil {
		return a.goldenGate.ctx
	}
	return a.baseCtx()
}

func goldenGatePrebuilt(cfg *config.Config) (string, error) {
	base := filepath.Join(cfg.XDGDataDir(), "reims-ctl", "prebuilt")
	entries, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	candidates := []string{base}
	for _, entry := range entries {
		if entry.IsDir() {
			candidates = append(candidates, filepath.Join(base, entry.Name()))
		}
	}
	for _, dir := range candidates {
		if goldengate.CheckHostPrereqs(goldengate.HostPrereqs{
			RuntimeActive: true, InjectReimsGPU: true, PrebuiltKextsDir: dir,
		}) == nil {
			return dir, nil
		}
	}
	return "", nil
}

func (a *App) InspectGoldenGateIPSW(path string) (*goldengate.IPSWInfo, error) {
	if path == "" {
		cfg := a.goldenGateConfig()
		path = filepath.Join(cfg.XDGCacheDir(), "goldengate", "UniversalMac_27.2.1_26B131_Restore.ipsw")
	}
	return goldengate.InspectIPSW(path)
}

func runGoldenGateCommand(ctx context.Context, dir string, env []string, w io.Writer, exe string, argv ...string) error {
	cmd := exec.CommandContext(ctx, exe, argv...)
	hideSubprocessWindow(cmd)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, w, w
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", filepath.Base(exe), argv[0], errors.Join(ctx.Err(), err))
	}
	return nil
}

type goldenGateSession struct {
	dir, exe, sshUser, script, qmpSocket string
	port                                 int
	args, env                            []string
	bridge                               *goldengate.LoopbackBridge
	writer                               io.Writer
}

func (j *goldenGateJob) buildInputs(ctx context.Context, opts goldengate.BuildOptions, cache string, manifest goldengate.Manifest) (map[string]string, error) {
	files := map[string]string{
		"kdk":          opts.KDKPath,
		"restore-ipsw": opts.IPSWPath,
	}
	if opts.ReleaseManifestPath != "" {
		files["hao-release"] = opts.ReleaseManifestPath
		if !opts.AllowUnsignedRelease && opts.ReleaseSignaturePath != "" {
			files["hao-release-signature"] = opts.ReleaseSignaturePath
		}
		for _, key := range []string{"hao-release", "hao-release-signature"} {
			if file := files[key]; file != "" {
				if st, err := os.Stat(file); err != nil {
					return nil, fmt.Errorf("open %s: %w", key, err)
				} else if !st.Mode().IsRegular() {
					return nil, fmt.Errorf("%s must be a regular file: %s", key, file)
				}
			}
		}
		dir, err := filepath.Abs(filepath.Dir(opts.ReleaseManifestPath))
		if err != nil {
			return nil, err
		}
		var signatureName string
		if opts.ReleaseSignaturePath != "" {
			signature, err := filepath.Abs(opts.ReleaseSignaturePath)
			if err != nil {
				return nil, err
			}
			if relative, err := filepath.Rel(dir, signature); err == nil {
				signatureName = relative
			}
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("read release assets directory: %w", err)
		}
		manifestName := filepath.Base(opts.ReleaseManifestPath)
		for _, entry := range entries {
			name := entry.Name()
			if name == manifestName || name == manifestName+".sig" || name == signatureName {
				continue
			}
			if entry.Type().IsRegular() {
				files[goldengate.ReleaseAssetKeyPrefix+name] = filepath.Join(dir, name)
			}
		}
	} else {
		var missing []string
		for _, input := range []struct{ key, name string }{
			{"kernel_repair_efi.tar", "kernel_repair_efi.tar"},
			{"kernel_repair_binding.tar", "kernel_repair_binding.tar"},
			{"intel_commpage_abi.hpp", "intel_commpage_abi.hpp"},
			{"psp_2.0.5", goldengate.PatcherSupportPkgFilename},
		} {
			file := filepath.Join(cache, "source-inputs", input.name)
			info, err := os.Stat(file)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			if err != nil || !info.Mode().IsRegular() {
				missing = append(missing, file)
				continue
			}
			files[input.key] = file
		}
		if len(missing) > 0 {
			return nil, fmt.Errorf("missing required Golden Gate source inputs: %s", strings.Join(missing, ", "))
		}
	}
	for _, asset := range manifest.SystemAssets {
		if asset.ID != "kdk" {
			continue
		}
		kdk, err := filepath.Abs(opts.KDKPath)
		if err != nil {
			return nil, err
		}
		digest, err := fetch.FileSHA256(kdk)
		if err != nil {
			return nil, fmt.Errorf("provide a valid local %s KDK: %w", goldengate.DefaultDonorBuild, err)
		}
		if !strings.EqualFold(digest, asset.SHA256) {
			err := fmt.Errorf("provide a valid local %s KDK: SHA-256 mismatch for %s", goldengate.DefaultDonorBuild, opts.KDKPath)
			if relative, relErr := filepath.Rel(filepath.Join(cache, asset.Name), kdk); relErr == nil && relative == "." {
				return nil, errors.Join(err, os.Remove(kdk))
			}
			return nil, err
		}
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return nil, err
	}
	for _, asset := range slices.Concat(manifest.Assets, manifest.SystemAssets) {
		switch asset.ID {
		case "restore-ipsw":
			if !opts.DownloadIPSW && filepath.Clean(opts.IPSWPath) != filepath.Join(cache, path.Base(asset.URL)) {
				continue
			}
		case "hao-patcher", "hao-runtime", "ipsw":
		case "opencore", "lilu", "cryptexfixup", "virtualsmc", "hfsplus", "tahoe-installer":
			if opts.ReleaseManifestPath != "" {
				continue
			}
		default:
			continue
		}
		dest := filepath.Join(cache, path.Base(asset.URL))
		files[asset.ID] = dest
		if _, err := os.Stat(dest); err == nil {
			if asset.SHA256 == "" {
				continue
			}
			digest, err := fetch.FileSHA256(dest)
			if err != nil {
				return nil, fmt.Errorf("check cached %s: %w", asset.Name, err)
			}
			if strings.EqualFold(digest, asset.SHA256) {
				continue
			}
			if err := os.Remove(dest); err != nil {
				return nil, fmt.Errorf("remove corrupt cached %s: %w", asset.Name, err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		j.progress(goldengate.StepDownload, 0, "Downloading "+asset.Name)
		if err := goldengate.DownloadFile(ctx, nil, asset.URL, dest, asset.SHA256, func(written, total int64) {
			if total > 0 {
				j.progress(goldengate.StepDownload, int(float64(written)*100/float64(total)), "")
			}
		}); err != nil {
			return nil, fmt.Errorf("download %s: %w", asset.Name, err)
		}
	}
	info, err := goldengate.InspectIPSW(files["restore-ipsw"])
	if err != nil {
		return nil, err
	}
	if !info.Supported {
		return nil, errors.New(info.Reason)
	}
	return files, nil
}

// The new SATA disk is the only blank internal physical disk of the requested size.
const goldenGateFindTarget = `find_target() {
    python3.14 - "$1" <<'PY'
import plistlib
import subprocess
import sys
listing = plistlib.loads(subprocess.check_output(["/usr/sbin/diskutil", "list", "-plist", "internal", "physical"]))
size = int(sys.argv[1]) * (1 << 30)
targets = [d["DeviceIdentifier"] for d in listing["AllDisksAndPartitions"]
           if d["Size"] == size and not d.get("Partitions") and not d.get("Content")]
if len(targets) != 1:
    sys.exit("Expected one blank internal Golden Gate target disk of the requested size")
print(targets[0])
PY
}
`

func runGoldenGateSession(ctx context.Context, session goldenGateSession) error {
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	var outputMu sync.Mutex
	output := vmstart.LineWriter(func(line string) {
		outputMu.Lock()
		defer outputMu.Unlock()
		fmt.Fprintln(session.writer, line)
	})
	if err := ctx.Err(); err != nil {
		return err
	}
	vm := exec.Command(session.exe, session.args...)
	hideSubprocessWindow(vm)
	vm.Dir, vm.Env, vm.Stdout, vm.Stderr = session.dir, session.env, output, output
	if err := vm.Start(); err != nil {
		return fmt.Errorf("start donor QEMU: %w", err)
	}
	done := make(chan struct{})
	var vmErr error
	go func() {
		vmErr = vm.Wait()
		close(done)
		stop()
	}()
	defer func() {
		select {
		case <-done:
			return
		default:
		}
		quitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if quitGoldenGateQEMU(quitCtx, session.qmpSocket) == nil {
			select {
			case <-done:
				return
			case <-quitCtx.Done():
			}
		}
		_ = vm.Process.Kill()
		<-done
	}()

	bootCtx, cancelBoot := context.WithTimeout(runCtx, 5*time.Minute)
	if err := waitGoldenGateSSH(bootCtx, session.port); err != nil {
		cancelBoot()
		select {
		case <-done:
			return fmt.Errorf("donor QEMU exited before SSH became ready: %w", errors.Join(ctx.Err(), vmErr, err))
		default:
			return fmt.Errorf("wait for donor SSH: %w", err)
		}
	}
	cancelBoot()
	ssh := exec.CommandContext(runCtx, "ssh", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=accept-new",
		"-o", "UserKnownHostsFile=known_hosts", "-p", strconv.Itoa(session.port), "-l", session.sshUser,
		"127.0.0.1", "/bin/bash -s")
	hideSubprocessWindow(ssh)
	ssh.Dir, ssh.Stdin, ssh.Stdout, ssh.Stderr = session.dir, strings.NewReader(session.script), output, output
	if err := ssh.Run(); err != nil {
		return fmt.Errorf("assemble Golden Gate in donor: %w", errors.Join(ctx.Err(), err))
	}
	quitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := quitGoldenGateQEMU(quitCtx, session.qmpSocket); err != nil {
		return fmt.Errorf("close donor QEMU after assembly: %w", err)
	}
	select {
	case <-done:
		return vmErr
	case <-quitCtx.Done():
		return fmt.Errorf("wait for donor QEMU exit: %w", quitCtx.Err())
	}
}

func quitGoldenGateQEMU(ctx context.Context, socket string) error {
	conn, err := qmp.Dial(ctx, "unix", socket)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return context.DeadlineExceeded
	}
	err = conn.ExecuteWithTimeout("quit", nil, remaining)
	if err != nil && (errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || err.Error() == "QMP quit: connection closed") {
		return nil
	}
	return err
}

func waitGoldenGateSSH(ctx context.Context, port int) error {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		dialer := net.Dialer{Timeout: time.Second}
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err == nil {
			if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
				return errors.Join(err, conn.Close())
			}
			banner, err := bufio.NewReader(conn).ReadSlice('\n')
			closeErr := conn.Close()
			if closeErr != nil {
				return closeErr
			}
			if err == nil && bytes.HasPrefix(banner, []byte("SSH-")) {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func extractGoldenGateEFI(archive, dir string) (err error) {
	in, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, in.Close()) }()
	gz, err := gzip.NewReader(in)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, gz.Close()) }()
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	reader := tar.NewReader(gz)
	var total int64
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			_, err = io.Copy(io.Discard, gz)
			return err
		}
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(header.Name, "/")
		if !fs.ValidPath(name) || (name != "EFI" && !strings.HasPrefix(name, "EFI/")) {
			return fmt.Errorf("invalid path in uploaded EFI: %q", header.Name)
		}
		rel, err := filepath.Localize(name)
		if err != nil {
			return err
		}
		path := filepath.Join(dir, rel)
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(path, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			total += header.Size
			if total > 256<<20 {
				return errors.New("extracted EFI exceeds 256 MiB")
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(out, reader)
			if err := errors.Join(copyErr, out.Close()); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported file type in uploaded EFI: %q", header.Name)
		}
	}
}
