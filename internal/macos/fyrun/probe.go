// Package fyrun boots a stopped Reims Q35 guest for an isolated, time-limited
// hardware test. It never hands a writable source disk to either hypervisor.
package fyrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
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
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

type Probe struct {
	Executable, Graphics, ROM, Output string
	Seconds                           int
	CPUs                              int
	Stdio                             bool
	Verbose                           bool
}

func (p Probe) Run(ctx context.Context, cfg *config.Config, name string) (err error) {
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		return errors.New("FyRun macOS probe requires Windows x64")
	}
	if p.Seconds < 1 || p.Seconds > 1800 || p.Output == "" {
		return errors.New("expected --seconds 1..1800 and a new output directory")
	}
	if p.CPUs < 0 || p.CPUs > 64 {
		return errors.New("expected --cpus 1..64 or 0 for the VM setting")
	}
	if err = p.prepare(ctx, cfg); err != nil {
		return err
	}
	src, err := openGuest(cfg, name)
	if err != nil {
		return err
	}
	defer src.close()
	if err = os.Mkdir(p.Output, 0700); err != nil {
		return fmt.Errorf("create new probe output: %w", err)
	}
	if err = os.MkdirAll(cfg.TempDir(), 0700); err != nil {
		return err
	}
	root, err := filepath.Abs(cfg.DataRoot)
	if err != nil {
		return err
	}
	tmp, err := filepath.Abs(cfg.TempDir())
	if err != nil {
		return err
	}
	actual, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		return err
	}
	if !strings.EqualFold(tmp, actual) || strings.Contains(tmp, ",") {
		return errors.New("FyRun needs a local temporary directory without symlinks or commas")
	}
	work, err := os.MkdirTemp(tmp, "fyrun-macos-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(work)) }()
	if err = src.prepareDisks(ctx, p.Executable, root, work, p.Verbose); err != nil {
		return err
	}
	return p.boot(ctx, src, root, work)
}

func (p *Probe) prepare(ctx context.Context, cfg *config.Config) error {
	if p.Executable == "" {
		inst, err := rt.ResolveForKind(cfg, rt.FyRunKind)
		if err != nil {
			return fmt.Errorf("install FyRun or provide --fyrun-exe: %w", err)
		}
		if err = rt.CheckCompatibility(rt.FyRunKind, "^1.0.0", *inst); err != nil {
			return err
		}
		p.Executable = inst.ControlPath()
	}
	for _, file := range []*string{&p.Executable, &p.Graphics, &p.ROM, &p.Output} {
		if *file == "" {
			return errors.New("missing FyRun executable, GPU DLL, ROM or output path")
		}
		abs, err := filepath.Abs(*file)
		if err != nil {
			return err
		}
		*file = abs
		if file != &p.Output {
			st, err := os.Stat(abs)
			if err != nil {
				return err
			}
			if !st.Mode().IsRegular() || st.Size() == 0 {
				return fmt.Errorf("expected nonempty file: %s", abs)
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for _, sub := range []string{"run", "img"} {
		help, err := host.RunHidden(ctx, nil, p.Executable, sub, "--help")
		if err != nil {
			return fmt.Errorf("FyRun %s capability probe: %w", sub, err)
		}
		if err = checkHelp(sub, string(help), p.Stdio); err != nil {
			return err
		}
	}
	if out, err := host.RunHidden(ctx, nil, p.Executable, "probe"); err != nil {
		return fmt.Errorf("FyRun WHP probe: %w: %.400s", err, out)
	}
	return nil
}

func checkHelp(sub, help string, stdio bool) error {
	flags := []string{"create", "info", "--backing", "--backing-root", "--json"}
	if sub == "run" {
		flags = []string{"--apple-profile", "--firmware-code", "--firmware-vars", "--nvme", "--nvme-opencore", "--backing-root", "--xhci", "--gpu-dylib", "--gpu-rom", "--display", "--pool-mib", "--cpus", "--memory-mib", "--timeout-secs", "--serial-log", "--quiet-serial", "--screenshot-out"}
		if stdio {
			flags = append(flags, "--control")
		}
	}
	found := map[string]bool{}
	for _, tok := range strings.Fields(help) {
		found[strings.Trim(tok, "[],:")] = true
	}
	for _, flag := range flags {
		if !found[flag] {
			return fmt.Errorf("FyRun %s does not advertise %s", sub, flag)
		}
	}
	return nil
}

func (p Probe) bootArgs(src *guest, root, work string) []string {
	cpus := p.CPUs
	if cpus == 0 {
		cpus = src.cpus
	}
	args := []string{"run", "--apple-profile", "macos",
		"--firmware-code", src.code, "--firmware-vars", filepath.Join(work, "vars.fd"),
		"--cpus", strconv.Itoa(cpus), "--memory-mib", strconv.Itoa(src.memory),
		"--backing-root", root, "--nvme", filepath.Join(work, "disk.qcow2"), "--nvme-opencore", filepath.Join(work, "opencore.qcow2"),
		"--xhci", "--gpu-dylib", p.Graphics, "--gpu-rom", p.ROM, "--display", "1280x720", "--pool-mib", "512",
		"--timeout-secs", strconv.Itoa(p.Seconds), "--quiet-serial", "--serial-log", filepath.Join(p.Output, "serial.log"),
		"--screenshot-out", filepath.Join(p.Output, "frame.png")}
	if p.Stdio {
		args = append(args, "--control", "stdio")
	}
	return args
}

func (p Probe) boot(ctx context.Context, src *guest, root, work string) error {
	log, err := os.OpenFile(filepath.Join(p.Output, "fyrun.log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	ctx, cancel := context.WithTimeout(ctx, time.Duration(p.Seconds+45)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.Executable, p.bootArgs(src, root, work)...)
	host.HideConsole(cmd)
	cmd.Dir = work
	cmd.Stderr = log
	if p.Stdio {
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
	}
	if err = cmd.Run(); err != nil {
		return fmt.Errorf("FyRun Q35 boot: %w (see %s)", err, log.Name())
	}
	frame := filepath.Join(p.Output, "frame.png")
	f, err := os.Open(frame)
	if err != nil {
		return fmt.Errorf("missing final frame: %w", err)
	}
	defer f.Close()
	size, err := png.DecodeConfig(f)
	if err != nil {
		return fmt.Errorf("invalid final frame: %w", err)
	}
	if !p.Stdio {
		handoff, err := xnuHandoff(filepath.Join(p.Output, "serial.log"))
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{
			"frame": frame, "width": size.Width, "height": size.Height,
			"xnu_handoff_observed": handoff, "desktop_verified": false,
		})
	}
	return nil
}

// An EFI progress message is evidence of a handoff, never of a working desktop.
func xnuHandoff(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	// Only inspect early EFI output. Verbose kernels may keep logging for minutes.
	early, err := io.ReadAll(io.LimitReader(f, 1<<20))
	return bytes.Contains(early, []byte("#[EB|LOG:HANDOFF TO XNU]")), err
}
