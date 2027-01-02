package hostcli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/nativemode/reclaim"
	"github.com/Nwflower/reims-go/internal/nativemode/supervisor"
)

type helperFlags struct {
	pid              uint
	ct               int64
	endpoint, ticket string
}

func (f *helperFlags) register(fs *flag.FlagSet) {
	fs.UintVar(&f.pid, "agent-pid", 0, "supervisor process ID")
	fs.Int64Var(&f.ct, "agent-create-time", 0, "kernel creation time in 100 ns units")
	fs.StringVar(&f.endpoint, "agent-pipe", "", "supervisor bootstrap endpoint")
	fs.StringVar(&f.ticket, "agent-ticket", "", "single-use bootstrap ticket")
}

func (f helperFlags) connect(ctx context.Context) (journal.ProcessIdentity, *prociso.LocalIPCClient, error) {
	agent := journal.ProcessIdentity{PID: uint32(f.pid), CreateTime100ns: f.ct}
	if agent.PID == 0 || uint(agent.PID) != f.pid || agent.PID == uint32(os.Getpid()) || f.ct <= 0 || f.endpoint == "" || f.ticket == "" {
		return agent, nil, errors.New("missing or invalid supervisor identity or IPC credentials")
	}
	if inJob, err := prociso.IsCurrentProcessInJob(); err != nil || inJob {
		return agent, nil, errors.Join(prociso.ErrBreakawayDenied, err)
	}
	if live, err := journal.ProcessAliveCheck(agent.PID, f.ct); err != nil || !live {
		return agent, nil, errors.New("supervisor identity unavailable")
	}
	c, err := prociso.DialProcessIPC(ctx, f.endpoint, f.ticket, agent)
	return agent, c, err
}

func cmdRMBroker(args []string) error {
	fs := flag.NewFlagSet("rm-broker", flag.ContinueOnError)
	var f helperFlags
	f.register(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected broker arguments")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	agent, c, err := f.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return reclaim.ServeRMBroker(context.Background(), agent, func(a reclaim.BrokerAccess) error {
		return c.CallContext(ctx, "broker_ready", a, nil)
	})
}

func cmdWatchdogDaemon(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("watchdog-daemon", flag.ContinueOnError)
	var f helperFlags
	f.register(fs)
	h := &cliHostOps{}
	fs.StringVar(&h.dataRoot, "data-root", "", "Reims data root directory")
	fs.StringVar(&h.manifestPath, "authorized-manifest", "", "trusted recovery manifest")
	fs.StringVar(&h.wailsExe, "wails-exe", "", "trusted desktop image")
	fs.StringVar(&h.wailsSHA256, "wails-sha256", "", "desktop SHA-256")
	interval := fs.Duration("heartbeat-interval", 2*time.Second, "heartbeat period")
	hang := fs.Duration("hang-timeout", 5*time.Second, "continuous unresponsiveness threshold")
	mode := fs.String("recovery-mode", "auto", "recovery strategy (auto|tier-b)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || strings.TrimSpace(h.dataRoot) == "" || *interval <= 0 || *hang <= *interval || (*mode != "auto" && *mode != "tier-b") {
		return errors.New("invalid watchdog configuration")
	}
	if h.manifestPath != "" {
		m, err := reclaim.LoadAuthorizedManifest(h.manifestPath)
		if err != nil {
			return err
		}
		h.authImages = m.Images
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	agent, c, err := f.connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	var bootstrap watchdogBootstrap
	if err := c.CallContext(ctx, "bootstrap", nil, &bootstrap); err != nil {
		return err
	}
	h.proof.WailsPID, h.proof.WailsCreateTime100ns = bootstrap.Desktop.PID, bootstrap.Desktop.CreateTime100ns
	access := bootstrap.Broker
	if access.Endpoint != "" {
		h.brokerID = access.Identity
		h.brokerEndpoint = access.Endpoint
	}
	if access.Endpoint != "" && *mode == "auto" {
		h.broker, err = reclaim.DialBroker(ctx, access, true)
		if err != nil {
			return fmt.Errorf("watchdog broker handshake: %w", err)
		}
		defer h.broker.Close()
	}
	wd := h.newWatchdog(agent, "", "", true)
	err = wd.Run(context.Background(), supervisor.Monitor{
		Agent: agent, Interval: *interval, HangTimeout: *hang,
		Ready: func() error { return c.CallContext(ctx, "watchdog_ready", nil, nil) },
		Bound: func(ctx context.Context, j *journal.SessionJournal) error {
			if !prociso.MatchesProcess(uint32(os.Getpid()), j.Watchdog) {
				return errors.New("WAL does not identify this watchdog")
			}
			return c.CallContext(ctx, "watchdog_bound", j.SessionID, nil)
		},
		Ping: func(ctx context.Context) (supervisor.Heartbeat, error) {
			var hb supervisor.Heartbeat
			err := c.CallContext(ctx, "ping", nil, &hb)
			return hb, err
		},
	})
	if h.broker != nil && err == nil {
		closeCtx, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		_ = h.broker.CloseSession(closeCtx)
	}
	if err != nil {
		return err
	}
	return writeJSON(out, map[string]any{"watchdog_completed": true})
}
