package cli

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	runtimesvc "github.com/Nwflower/reims-go/internal/service/runtime"
	"github.com/Nwflower/reims-go/internal/version"
)

func syncStaticRuntimeKinds(dataRoot string) {
	kr := rt.NewKindRegistry()
	for _, rk := range plugin.LoadStaticRuntimeKinds(dataRoot, version.Version) {
		_ = kr.Register(rt.KindSpec{
			Kind:              rk.Kind,
			Name:              rk.Name,
			NameZh:            rk.Name.ZhCN,
			NameEn:            rk.Name.EnUS,
			RequiredFiles:     rk.RequiredFiles,
			DefaultAPIVersion: rk.DefaultAPIVer,
			ControlExecutable: rk.ControlExecutable,
			UtilityExecutable: rk.UtilityExecutable,
			ControlQemuEnv:    rk.ControlQemuEnv,
			PluginID:          rk.PluginID,
		})
	}
	rt.SetDefaultKindRegistry(kr)
}

func activateRuntime(ctx context.Context, cfg *config.Config, loc i18n.Locale, commit string) error {
	return rt.Activate(ctx, cfg, commit, func(warning error) {
		fmt.Fprintln(os.Stderr, i18n.FormatCLIError(loc, warning))
	})
}

func cmdRuntime(cfg *config.Config, loc i18n.Locale, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: reims-go runtime <available|fetch|install|list|use|remove>")
	}
	if cfg != nil {
		syncStaticRuntimeKinds(cfg.DataRoot)
	}
	switch args[0] {
	case "install":
		if len(args) < 2 {
			return fmt.Errorf("usage: reims-go runtime install <archive.tar.zst|zip>")
		}
		inst, _, err := runtimesvc.New(nil).InstallArchive(context.Background(), cfg, loc, args[1], func(ctx context.Context, cfg *config.Config, commit string) (string, error) {
			if err := activateRuntime(ctx, cfg, loc, commit); err != nil {
				return "", err
			}
			return cfg.ActiveRuntime, nil
		})
		if err != nil {
			return err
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
			return fmt.Errorf("usage: reims-go runtime use <commit|kind/commit>")
		}
		target := args[1]
		if kind, commit, hasKind := strings.Cut(target, "/"); hasKind && kind != "" && !strings.EqualFold(kind, rt.DefaultKind) {
			if err := rt.ActivateForKind(context.Background(), cfg, kind, commit, nil); err != nil {
				return runtimesvc.TranslateActivateError(loc, target, err)
			}
			fmt.Println(i18n.T(loc, "runtime.activated", target))
			return nil
		}
		if err := activateRuntime(context.Background(), cfg, loc, target); err != nil {
			return runtimesvc.TranslateActivateError(loc, target, err)
		}
		fmt.Println(i18n.T(loc, "runtime.activated", cfg.ActiveRuntime))
		return nil
	case "remove", "rm", "delete":
		if len(args) < 2 {
			return fmt.Errorf("usage: reims-go runtime remove <commit>")
		}
		inst, err := runtimesvc.Remove(cfg, loc, args[1])
		if err != nil {
			return err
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
