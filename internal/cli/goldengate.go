package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/goldengate"
)

type GoldenGateBackend struct {
	Status  func() (fmt.Stringer, error)
	Inspect func(string) (*goldengate.IPSWInfo, error)
	Import  func(goldengate.ImportOptions) (*goldengate.BuildResult, error)
	Build   func(goldengate.BuildOptions) (*goldengate.BuildResult, error)
}

var newGoldenGateBackend func(*config.Config, context.Context, func(string), func(string) error) GoldenGateBackend

// RegisterGoldenGateBackend connects the app package, which already imports cli
// for the desktop start handoff.
func RegisterGoldenGateBackend(factory func(*config.Config, context.Context, func(string), func(string) error) GoldenGateBackend) {
	newGoldenGateBackend = factory
}

func cmdGoldenGate(cfg *config.Config, args []string, viaWindow bool) error {
	if args[0] != "inspect-goldengate" && args[0] != "inspect-goldengate-ipsw" {
		if err := requireCLIMacOSEnabled(cfg, cfg.Locale); err != nil {
			return err
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	log := func(line string) { fmt.Fprintln(os.Stderr, line) }
	backend := newGoldenGateBackend(cfg, ctx, log, func(name string) error {
		return startVMWithDriver(ctx, cfg, driver.BuiltinReimsMacOSDriverID, name, viaWindow)
	})
	return runGoldenGate(backend, args, os.Stdout)
}

func runGoldenGate(backend GoldenGateBackend, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("vm "+args[0], flag.ContinueOnError)
	out := json.NewEncoder(stdout)
	out.SetIndent("", "  ")
	switch args[0] {
	case "goldengate-status":
		asJSON := fs.Bool("json", false, "Print status as JSON")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("usage: reims-go vm goldengate-status [--json]")
		}
		status, err := backend.Status()
		if err != nil {
			return err
		}
		if *asJSON {
			return out.Encode(status)
		}
		_, err = fmt.Fprintln(stdout, status)
		return err
	case "inspect-goldengate", "inspect-goldengate-ipsw":
		if len(args) != 2 || args[1] == "" {
			return fmt.Errorf("usage: reims-go vm %s <path>", args[0])
		}
		info, err := backend.Inspect(args[1])
		if err != nil {
			return err
		}
		return out.Encode(info)
	case "import-goldengate":
		var opts goldengate.ImportOptions
		goldenGateTargetFlags(fs, &opts.Name, &opts.Dir, &opts.CPUs, &opts.Memory, &opts.Resolution, &opts.GPU, &opts.InjectReimsGPU, &opts.Start)
		fs.StringVar(&opts.DiskPath, "disk", "", "Existing system disk image")
		fs.StringVar(&opts.OpenCorePath, "opencore", "", "Custom OpenCore image with OVMF beside it")
		fs.StringVar(&opts.EFIDir, "efi-dir", "", "Directory containing the boot EFI tree")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("unexpected arguments for vm import-goldengate: %v", fs.Args())
		}
		result, err := backend.Import(opts)
		if err != nil {
			return err
		}
		return out.Encode(result)
	case "build-goldengate":
		var opts goldengate.BuildOptions
		goldenGateTargetFlags(fs, &opts.Name, &opts.Dir, &opts.CPUs, &opts.Memory, &opts.Resolution, &opts.GPU, &opts.InjectReimsGPU, &opts.Start)
		fs.StringVar(&opts.DonorVM, "donor", "", "Stopped Tahoe donor VM")
		fs.StringVar(&opts.SSHUser, "ssh-user", "", "SSH login user on the donor")
		fs.StringVar(&opts.ReleaseManifestPath, "release-manifest", "", "Optional hao release.json")
		fs.StringVar(&opts.ReleaseSignaturePath, "release-signature", "", "Signature for the hao release manifest")
		fs.BoolVar(&opts.AllowUnsignedRelease, "allow-unsigned-release", false, "Use the supplied hao manifest without its signature")
		fs.StringVar(&opts.IPSWPath, "ipsw", "", "Local Golden Gate restore IPSW")
		fs.BoolVar(&opts.DownloadIPSW, "download-ipsw", false, "Download the Golden Gate IPSW from Apple")
		fs.StringVar(&opts.KDKPath, "kdk", "", "Local Tahoe donor KDK")
		fs.StringVar(&opts.WorkDir, "work-dir", "", "Directory for the temporary donor session")
		fs.StringVar(&opts.DiskSize, "disk-size", "80G", "Target disk size")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("unexpected arguments for vm build-goldengate: %v", fs.Args())
		}
		result, err := backend.Build(opts)
		if err != nil {
			return err
		}
		return out.Encode(result)
	}
	return fmt.Errorf("unknown Golden Gate command %q", args[0])
}

func goldenGateTargetFlags(fs *flag.FlagSet, name, dir *string, cpus *int, memory, resolution, gpu *string, inject, start *bool) {
	fs.StringVar(name, "name", "", "Target VM name")
	fs.StringVar(dir, "dir", "", "Target VM directory")
	fs.IntVar(cpus, "cpus", 0, "vCPU count")
	fs.StringVar(memory, "memory", "12G", "Target RAM size")
	fs.StringVar(resolution, "resolution", "", "Window resolution WxH")
	fs.StringVar(gpu, "gpu", "auto", "GPU selector or Vulkan ICD JSON path")
	fs.BoolVar(inject, "inject-reims-gpu", false, "Stage the Reims GPU kexts in the EFI tree")
	fs.BoolVar(start, "start", false, "Start after registering the VM")
}
