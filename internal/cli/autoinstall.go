package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func cmdVMAutoInstall(cfg *config.Config, _ i18n.Locale, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: reims-go vm autoinstall <list|preflight|status|resume|stop|diagnostic> [flags] [vm]")
	}
	sub := args[0]
	fs := flag.NewFlagSet("vm autoinstall "+sub, flag.ContinueOnError)
	driverID := fs.String("driver", driver.BuiltinReimsMacOSDriverID, "Guest VM driver ID")
	pluginID := fs.String("plugin", "", "Auto-installer plugin ID (default: first enabled provider)")
	guestLang := fs.String("guest-lang", "zh-Hans:0", "Guest language with :0 US keyboard layout")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	mgr, _, err := openCLIPluginManager(cfg, false)
	if err != nil {
		return err
	}
	defer mgr.Close()

	providers := mgr.Registry().AutoInstallers()
	if sub == "list" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(providers)
	}
	if len(providers) == 0 {
		return errors.New("no enabled auto-installer plugin found")
	}
	pid := strings.TrimSpace(*pluginID)
	if pid == "" {
		pid = providers[0].PluginID
	}

	vmName := ""
	if fs.NArg() > 0 {
		vmName = strings.TrimSpace(fs.Arg(0))
	}
	vmRef := ""
	if vmName != "" {
		vmRef = driver.NewVMRef(*driverID, vmName).Key()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var method string
	payload := map[string]any{"vm": vmRef}
	switch sub {
	case "preflight":
		method = "autoinstall/preflight"
		payload["guest_lang"] = *guestLang
	case "status":
		method = "autoinstall/status"
	case "resume":
		if vmRef == "" {
			return errors.New("usage: reims-go vm autoinstall resume <vm>")
		}
		method = "autoinstall/resume"
	case "stop":
		if vmRef == "" {
			return errors.New("usage: reims-go vm autoinstall stop <vm>")
		}
		method = "autoinstall/stop"
	case "diagnostic":
		if vmRef == "" {
			return errors.New("usage: reims-go vm autoinstall diagnostic <vm>")
		}
		method = "autoinstall/diagnosticSummary"
	default:
		return fmt.Errorf("unknown vm autoinstall subcommand %q", sub)
	}

	var out any
	if err := mgr.CallSidecar(ctx, pid, method, payload, &out); err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}
