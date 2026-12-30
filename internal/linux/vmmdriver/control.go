package vmmdriver

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/linux/vmmproto"
	"github.com/Nwflower/reims-go/internal/nativemode/firstframe"
)

const (
	defaultReadyTimeout    = 15 * time.Second
	maxControlEventRing    = vmmproto.MaxControlEventRing
	ControlProtocolVersion = vmmproto.ControlProtocolVersion
	ExitCodePoweroff       = vmmproto.ExitCodePoweroff
	ExitCodeReboot         = vmmproto.ExitCodeReboot
	GracefulNotSent        = vmmproto.GracefulNotSent
	GracefulSentAck        = vmmproto.GracefulSentAck
	GracefulIndeterminate  = vmmproto.GracefulIndeterminate
)

type ReadyEvent = vmmproto.ReadyEvent
type StatusResult = vmmproto.StatusResult
type ExitStatus = vmmproto.ExitStatus
type Process = vmmproto.Process
type Launcher = vmmproto.Launcher
type PortForward = vmmproto.PortForward
type RPCError = vmmproto.RPCError
type ControlEvent = vmmproto.ControlEvent
type GracefulOutcome = vmmproto.GracefulOutcome
type SessionGenCounter = vmmproto.SessionGenCounter
type DisplayInfo = vmmproto.DisplayInfo
type HostWindowStateProbe = vmmproto.HostWindowStateProbe

// ControlClient adds driver console operations, including PNG transforms,
// without requiring those dependencies in the standalone host.
type ControlClient struct {
	*vmmproto.ControlClient
	mu             sync.Mutex
	pointerButtons uint8
	lastPtrX       uint32
	lastPtrY       uint32
	hasLastPtr     bool
}

func StartControlClient(ctx context.Context, proc Process, onExit func(ExitStatus), stderrSink io.Writer) (*ControlClient, ReadyEvent, error) {
	client, ready, err := vmmproto.StartControlClientWithDiagnostics(ctx, proc, onExit, stderrSink, func(event string) {
		slog.Debug("reims-vmm: ignoring unknown control event", "event", event)
	})
	if err != nil {
		return nil, ready, err
	}
	return &ControlClient{ControlClient: client}, ready, nil
}

func (c *ControlClient) isDone() bool {
	select {
	case <-c.Done():
		return true
	default:
		return false
	}
}

func DefaultLauncher() Launcher { return vmmproto.DefaultLauncher() }

// ClassifyExitCode retains the original entry point for driver callers.
var ClassifyExitCode = vmmproto.ClassifyExitCode

func DefaultHostWindowStateProbe(pid uint32) (uint64, bool, bool) {
	return vmmproto.DefaultHostWindowStateProbe(pid)
}

func WaitClientFirstFrame(ctx context.Context, client *ControlClient, pid uint32, requireFullscreen bool,
	timeout time.Duration, stillPinned func() bool, hostProbe HostWindowStateProbe) (firstframe.Result, error) {
	if client == nil {
		return firstframe.Result{}, firstframe.ErrDisconnected
	}
	return vmmproto.WaitClientFirstFrame(ctx, client.ControlClient, pid, requireFullscreen, timeout, stillPinned, hostProbe)
}
