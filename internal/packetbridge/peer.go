package packetbridge

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/networkmsg"
)

// The launcher supplies the executable. A VM state file can identify its
// process, but must never choose the executable or downgrade FyRun to QEMU.
type peerIdentity struct {
	pid     uint32
	created int64
}

func (p peerIdentity) waitRegistered(ctx context.Context, cfg Config, alive func() bool) error {
	fyrun := cfg.FyRunPath != ""
	name := "qemu.pid"
	if fyrun {
		name = "fyrun.state.json"
		if p.created <= 0 {
			return networkmsg.Error("packet_peer", nil)
		}
	}
	path := filepath.Join(cfg.VMDir, name)
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !alive() {
			return networkmsg.Error("packet_peer", nil)
		}
		raw, err := os.ReadFile(path)
		if fyrun {
			// The launcher atomically publishes this after Start. Only absence
			// is transient. A malformed or stale state cannot authorize a peer.
			if !errors.Is(err, os.ErrNotExist) {
				var st struct {
					PID       uint32 `json:"pid"`
					CreatedAt int64  `json:"created_at"`
				}
				if err != nil || json.Unmarshal(raw, &st) != nil || st.PID != p.pid || st.CreatedAt != p.created || !alive() {
					return networkmsg.Error("packet_peer", err)
				}
				return nil
			}
		} else if err == nil {
			registered, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 32)
			if err == nil && registered == uint64(p.pid) {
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

func (cfg Config) verifyImage(actualPath string) error {
	expectedPath := cfg.QEMUPath
	if cfg.FyRunPath != "" {
		expectedPath = cfg.FyRunPath
	}
	actual, err := os.Stat(actualPath)
	if err != nil {
		return err
	}
	expected, err := os.Stat(expectedPath)
	if err != nil || !os.SameFile(actual, expected) {
		return networkmsg.Error("packet_peer", err)
	}
	return nil
}

// AuthorizeQEMUPeer and AuthorizeFyRunPeer authenticate only AF_UNIX
// management channels. The Windows switch uses a separate pipe listener.
func AuthorizeQEMUPeer(ctx context.Context, conn net.Conn, vmDir, exe string) error {
	return authorizeUnix(ctx, conn, Config{VMDir: vmDir, QEMUPath: exe})
}

func AuthorizeFyRunPeer(ctx context.Context, conn net.Conn, vmDir, exe string) error {
	return authorizeUnix(ctx, conn, Config{VMDir: vmDir, FyRunPath: exe})
}

func authorizeUnix(ctx context.Context, conn net.Conn, cfg Config) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		// SLIRP can originate loopback TCP from the correct process.
		return networkmsg.Error("legacy_transport", nil)
	}
	if cfg.VMDir == "" || (cfg.QEMUPath == "") == (cfg.FyRunPath == "") {
		return networkmsg.Error("packet_peer", nil)
	}
	return verifyUnixPeer(ctx, uc, cfg)
}
