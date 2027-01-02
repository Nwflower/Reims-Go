package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	runtimesvc "github.com/Nwflower/reims-go/internal/service/runtime"
)

// runtime available [--alpha]: published runtimes.
func cmdRuntimeAvailable(cfg *config.Config, loc i18n.Locale, args []string) error {
	fs := flag.NewFlagSet("runtime available", flag.ContinueOnError)
	alpha := alphaFlag(fs, cfg, "Include alpha runtimes")
	if err := fs.Parse(flagsFirst(args)); err != nil {
		return err
	}
	list, err := runtimesvc.NewForHost().ListRemote(context.Background(), *alpha, false)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Println(i18n.T(loc, "runtime.remote.empty"))
		return nil
	}
	fmt.Printf("%-12s %-10s %-11s %9s  %s\n", "COMMIT", "CHANNEL", "PUBLISHED", "SIZE", "INSTALLED")
	for _, r := range list {
		mark := ""
		if rt.IsInstalled(cfg, r.Commit) {
			mark = "*"
		}
		date := r.PublishedAt
		if len(date) >= 10 {
			date = date[:10]
		}
		fmt.Printf("%-12s %-10s %-11s %9s  %s\n", r.Commit, r.Channel, date, humanBytes(r.ArchiveSize), mark)
	}
	return nil
}

// runtime fetch [commit|latest] [--alpha]: download, verify, install, activate.
func cmdRuntimeFetch(cfg *config.Config, loc i18n.Locale, args []string) error {
	fs := flag.NewFlagSet("runtime fetch", flag.ContinueOnError)
	alpha := alphaFlag(fs, cfg, "Allow alpha runtimes for \"latest\"")
	if err := fs.Parse(flagsFirst(args)); err != nil {
		return err
	}
	want := fs.Arg(0)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var bar *progressLine
	res, err := runtimesvc.NewForHost().FetchAndInstall(ctx, cfg, want, *alpha, runtimesvc.FetchOptions{
		OnDownloadStart: func(r rt.Remote) {
			fmt.Println(i18n.T(loc, "runtime.remote.downloading", r.Commit, r.Channel, humanBytes(r.ArchiveSize)))
			bar = newProgressLine()
		},
		OnProgress: func(_ rt.Remote, done, total int64) {
			if bar == nil {
				return
			}
			p := -1.0
			if total > 0 {
				p = float64(done) * 100 / float64(total)
			}
			bar.update(host.Update{Kind: host.KindProgress, Done: done, Total: total, Percent: p})
		},
		OnDownloadDone: func() {
			if bar != nil {
				bar.finish()
			}
		},
		Activate: func(ctx context.Context, cfg *config.Config, commit string) (string, error) {
			if err := activateRuntime(ctx, cfg, loc, commit); err != nil {
				return "", err
			}
			return cfg.ActiveRuntime, nil
		},
	})
	if errors.Is(err, context.Canceled) {
		fmt.Println(i18n.T(loc, "runtime.remote.paused"))
		return nil
	}
	if err != nil {
		return err
	}
	fmt.Println(i18n.T(loc, "runtime.activated", res.Commit))
	return nil
}

// alphaFlag registers --alpha, defaulting to the configured channel, and
// --candidate as an alias for scripts written before the rename.
func alphaFlag(fs *flag.FlagSet, cfg *config.Config, usage string) *bool {
	v := fs.Bool("alpha", rt.NormalizeChannel(cfg.RuntimeChannel) == rt.ChannelAlpha, usage)
	fs.BoolVar(v, "candidate", *v, "Deprecated alias of --alpha")
	return v
}

// flagsFirst moves "-x" arguments before positional ones, so
// "fetch latest --alpha" works like "fetch --alpha latest" (the flag package
// stops at the first positional argument).
func flagsFirst(args []string) []string {
	var flags, rest []string
	for _, a := range args {
		if len(a) > 1 && a[0] == '-' {
			flags = append(flags, a)
		} else {
			rest = append(rest, a)
		}
	}
	return append(flags, rest...)
}
