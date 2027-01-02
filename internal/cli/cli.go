package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/Nwflower/reims-go/internal/android/androiddriver"
	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/dataroot"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/netproxy"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/version"
)

// Package cli is reims-go's command-line mode. The single reims-go.exe opens
// the desktop window when started without a command and runs this package
// when given one (see main.go); both share the internal/ packages.

// Main runs one command and returns the process exit code.
func Main(args []string) int {
	i18n.SetDetailRedactor(host.RedactText)
	loc, err := run(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %s\n", i18n.FormatCLIError(loc, err))
		return 1
	}
	return 0
}

// IsCommand reports whether args ask for command-line mode rather than the
// desktop window: anything except no arguments or the window's own flags.
func IsCommand(args []string) bool {
	_, isWindow := ParseWindowArgs(args)
	return !isWindow
}

func run(args []string) (i18n.Locale, error) {
	if err := config.CheckFirstRunIsolation(); err != nil {
		return i18n.Detect(), err
	}
	fs := flag.NewFlagSet("reims-go", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	langFlag := fs.String("lang", "", "UI/CLI language: auto | zh-CN | en-US | <BCP-47> | en-XA")
	dataRootFlag := fs.String("data-root", "", "Override reims-go data root directory")
	helpFlag := fs.Bool("help", false, "Show CLI usage")
	hFlag := fs.Bool("h", false, "Show CLI usage")
	versionFlag := fs.Bool("v", false, "Show current version")
	fs.BoolVar(versionFlag, "version", false, "Show current version")
	if err := fs.Parse(args); err != nil {
		return i18n.Detect(), err
	}

	rest := fs.Args()
	help := *helpFlag || *hFlag
	usage := len(rest) == 0 || help
	if !help && (*versionFlag || len(rest) > 0 && rest[0] == "version") {
		fmt.Printf("reims-go %s\n", version.Version)
		return "", nil
	}
	loc := i18n.EffectiveLocale(i18n.ParsePreference(*langFlag))
	if !usage && rest[0] == "adb-shell" {
		if len(rest) != 2 {
			return loc, fmt.Errorf("usage: reims-go adb-shell 127.0.0.1:PORT")
		}
		return loc, (&androiddriver.ADBClient{}).InteractiveShell(context.Background(), rest[1], os.Stdin, os.Stdout)
	}
	safeRead := usage || readOnlySafeCommand(rest[0]) && rest[0] != "doctor" ||
		len(rest) > 1 && rest[0] == "vm" && vmQuery(rest[1:])
	var root dataroot.Status
	var release func()
	var err error
	cfgPath := ""
	if *dataRootFlag != "" {
		cfgPath = filepath.Join(*dataRootFlag, "reims-go.json")
		if !safeRead {
			root, release, err = dataroot.OpenForUse(*dataRootFlag, version.Version, loc)
		}
	} else if !safeRead {
		// Lock before reading the pointer so the command cannot write to a stale location.
		release, err = config.LockForUse(loc)
	}
	if err != nil && !safeRead {
		return loc, err
	}
	if release != nil {
		release = sync.OnceFunc(release)
		defer release()
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return i18n.Detect(), err
	}
	if *dataRootFlag != "" {
		cfg.DataRoot = *dataRootFlag
	}
	netproxy.SetGitHubMirrorConfig(netproxy.GitHubMirrorConfig{
		Enabled: cfg.GitHubMirrorEnabled,
		URL:     cfg.GitHubMirrorURL,
	})
	// Same check and upgrade the GUI runs on startup (internal/dataroot).
	if *dataRootFlag == "" && release != nil {
		root = dataroot.Open(cfg.DataRoot, version.Version)
	}
	// Load enabled static language packs and runtime kinds from <DataRoot>/plugins
	// before resolving effective locale or running runtime commands.
	plugin.LoadStaticLocalePacks(cfg.DataRoot)
	syncStaticRuntimeKinds(cfg.DataRoot)

	if *langFlag != "" {
		cfg.Locale = i18n.ParsePreference(*langFlag)
	}
	loc = i18n.EffectiveLocale(cfg.Locale)
	cfg.Locale = loc

	if usage {
		printUsage(loc)
		return loc, nil
	}
	// A folder open read-only (written by a newer release, damaged version
	// record, failed upgrade) only serves commands that never write to it.
	if root.ReadOnly && !readOnlySafeCommand(rest[0]) {
		return loc, dataroot.Error(loc, root)
	}

	switch rest[0] {
	case "doctor":
		return loc, cmdDoctor(cfg, loc, root, rest[1:])
	case "runtime":
		return loc, cmdRuntime(cfg, loc, rest[1:])
	case "vm":
		return loc, cmdVM(cfg, loc, rest[1:], canHandoffDataRoot(cfg.DataRoot))
	case "installer":
		return loc, cmdInstaller(cfg, loc, rest[1:])
	case "plugin":
		if len(rest) > 1 && rest[1] == "connect" {
			// The long-lived stdio bridge runs subsequent operations in the desktop.
			release()
		}
		return loc, cmdPlugin(cfg, loc, rest[1:])
	case "host":
		return loc, cmdHost(cfg, rest[1:])
	case "help", "-h", "--help":
		printUsage(loc)
		return loc, nil
	default:
		return loc, fmt.Errorf("unknown command %q", rest[0])
	}
}

func printUsage(loc i18n.Locale) {
	if isAppleCreateDriver(defaultCreateDriver()) {
		printAppleUsage(loc)
		return
	}
	fmt.Println(i18n.T(loc, "cli.usage.header"))
	fmt.Println("\n" + i18n.T(loc, "cli.usage.section_usage"))
	fmt.Println(i18n.T(loc, "cli.usage.line_gui"))
	fmt.Println(i18n.T(loc, "cli.usage.line_cmd"))
	fmt.Println("\n" + i18n.T(loc, "cli.usage.ps_hint"))
	fmt.Println("\n" + i18n.T(loc, "cli.usage.section_commands"))
	for _, k := range []string{
		"cli.usage.cmd_doctor",
		"cli.usage.cmd_rt_avail",
		"cli.usage.cmd_rt_fetch",
		"cli.usage.cmd_rt_install",
		"cli.usage.cmd_rt_list",
		"cli.usage.cmd_rt_use",
		"cli.usage.cmd_rt_remove",
		"cli.usage.cmd_vm_list",
		"cli.usage.cmd_vm_create",
		"cli.usage.cmd_vm_import",
		"cli.usage.cmd_vm_set",
		"cli.usage.cmd_vm_resize",
		"cli.usage.cmd_vm_compact",
		"cli.usage.cmd_vm_start",
		"cli.usage.cmd_vm_fyrun_probe",
		"cli.usage.cmd_vm_stop",
		"cli.usage.cmd_vm_suspend",
		"cli.usage.cmd_vm_resume",
		"cli.usage.cmd_vm_discard_suspend",
		"cli.usage.cmd_vm_type",
		"cli.usage.cmd_inst_list",
		"cli.usage.cmd_inst_dl",
		"cli.usage.cmd_inst_cached",
		"cli.usage.cmd_inst_del",
		"cli.usage.cmd_plugin",
		"cli.usage.cmd_version",
	} {
		fmt.Println(i18n.T(loc, k))
		if k == "cli.usage.cmd_vm_fyrun_probe" {
			if loc == i18n.ZhCN {
				fmt.Println("  vm migrate [选项] <名称>      检查、迁移或回滚 x86 macOS 虚拟机到 FyRun")
			} else {
				fmt.Println("  vm migrate [options] <name> Check, migrate, or roll back an x86 macOS VM for FyRun")
			}
		}
	}
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// readOnlySafeCommand reports whether cmd runs without writing to the data
// folder, so it may run while the folder is open read-only.
func cmdHost(cfg *config.Config, args []string) error {
	if len(args) == 0 || args[0] != "raw-disks" {
		return fmt.Errorf("usage: reims-go host raw-disks [--json]")
	}
	fs := flag.NewFlagSet("host raw-disks", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	list, err := host.ListRawPartitions(cfg.DataRoot)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(list)
	}
	if len(list) == 0 {
		fmt.Println("No eligible unmounted raw partitions or offline disks found.")
		return nil
	}
	for _, c := range list {
		apfs := ""
		if c.IsAPFS {
			apfs = " [APFS]"
		}
		fmt.Printf("%-46s  %7.1f GiB  disk=%d part=%d%s\n", c.DevicePath, float64(c.SizeBytes)/float64(1<<30), c.DiskNumber, c.PartitionNumber, apfs)
	}
	return nil
}

func readOnlySafeCommand(cmd string) bool {
	switch cmd {
	case "version", "help", "-h", "--help", "doctor", "host":
		return true
	}
	return false
}
