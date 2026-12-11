package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/i18n"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func activateRuntime(ctx context.Context, cfg *config.Config, loc i18n.Locale, commit string) error {
	return rt.Activate(ctx, cfg, commit, func(warning error) {
		fmt.Fprintln(os.Stderr, i18n.FormatCLIError(loc, warning))
	})
}

func cmdRuntime(cfg *config.Config, loc i18n.Locale, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: reims-go runtime <available|fetch|install|list|use|remove>")
	}
	switch args[0] {
	case "install":
		if len(args) < 2 {
			return fmt.Errorf("usage: reims-go runtime install <archive.tar.zst|zip>")
		}
		inst, err := rt.InstallFromArchive(cfg, args[1])
		if err != nil {
			if errors.Is(err, rt.ErrRuntimeInUse) {
				return i18n.NewCodedError(loc, "E_RUNTIME_IN_USE", "runtime.install_in_use", nil, err)
			}
			return err
		}
		if inst.Kind != rt.StambhaKind {
			if err := activateRuntime(context.Background(), cfg, loc, inst.Commit); err != nil {
				return err
			}
		}
		fmt.Println(i18n.T(loc, "runtime.installed", inst.Commit, inst.Dir))
		return nil
	case "list":
		list, err := rt.List(cfg)
		if err != nil {
			return err
		}
		if len(list) == 0 {
			fmt.Println(i18n.T(loc, "runtime.empty"))
			return nil
		}
		modes := make(map[string]rt.Installed)
		for _, item := range list {
			if item.BundledWith != "" {
				modes[item.BundledWith] = item
			}
		}
		for _, item := range list {
			if item.BundledWith != "" {
				continue
			}
			mark := " "
			if item.Active {
				mark = "*"
			}
			kind := item.Kind
			if kind == "" {
				kind = item.Manifest.EffectiveKind()
			}
			apiVer := item.Manifest.EffectiveRuntimeAPI()
			caps := strings.Join(item.Manifest.EffectiveCapabilities(), ",")
			if caps != "" {
				caps = " [" + caps + "]"
			}
			fmt.Printf("%s %-11s %-12s api=%-6s %s%s (%s)\n", mark, kind, item.Commit, apiVer, item.Manifest.QemuVersion, caps, item.Dir)
			if mode, ok := modes[item.Commit]; kind == rt.DefaultKind && ok {
				modeMark := " "
				if mode.Active {
					modeMark = "*"
				}
				fmt.Printf("    %s %s  %s\n", modeMark, mode.Commit, i18n.T(loc, "runtime.bundled_legacy_graphics", item.Commit))
			}
		}
		return nil
	case "use":
		if len(args) < 2 {
			return fmt.Errorf("usage: reims-go runtime use <commit>")
		}
		if err := activateRuntime(context.Background(), cfg, loc, args[1]); err != nil {
			if errors.Is(err, rt.ErrNotFound) {
				return errors.New(i18n.T(loc, "runtime.not_found", args[1]))
			}
			return err
		}
		fmt.Println(i18n.T(loc, "runtime.activated", cfg.ActiveRuntime))
		return nil
	case "remove", "rm", "delete":
		if len(args) < 2 {
			return fmt.Errorf("usage: reims-go runtime remove <commit>")
		}
		inst, err := rt.Remove(cfg, args[1])
		if err != nil {
			switch {
			case errors.Is(err, rt.ErrNotFound):
				return fmt.Errorf("%s", i18n.T(loc, "runtime.not_found", args[1]))
			case errors.Is(err, rt.ErrRemoveActive):
				return fmt.Errorf("%s", i18n.T(loc, "runtime.remove_active", args[1]))
			case errors.Is(err, rt.ErrBundledRuntime):
				return errors.New(i18n.T(loc, "runtime.remove_bundled"))
			case errors.Is(err, rt.ErrRuntimeInUse):
				return fmt.Errorf("%s", i18n.T(loc, "runtime.remove_in_use", args[1]))
			default:
				return err
			}
		}
		fmt.Println(i18n.T(loc, "runtime.removed", inst.Commit, inst.Dir))
		return nil
	case "available":
		return cmdRuntimeAvailable(cfg, loc, args[1:])
	case "fetch":
		return cmdRuntimeFetch(cfg, loc, args[1:])
	default:
		return fmt.Errorf("unknown runtime subcommand %q", args[0])
	}
}
