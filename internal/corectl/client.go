package corectl

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"github.com/Nwflower/reims-go/internal/coreipc"
)

// Client is bound to the exact process that answered the discovery ping.
type Client struct {
	Info    Info
	ExePath string
	conn    *coreipc.Conn
}

func (c *Client) Close() error { return c.conn.Close() }

// Discover returns ErrNotRunning only for an absent or confirmed stale
// instance. Never downgrade a failed authentication to legacy window IPC.
func Discover(ctx context.Context, instanceID string) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := instanceDir(instanceID)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, recordName)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		held, err := lockHeld(dir)
		if err != nil {
			return nil, err
		}
		if held {
			return nil, ErrUnavailable
		}
		return nil, ErrNotRunning
	}
	if err != nil {
		return nil, err
	}
	var r record
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	if r.Version != protocolVersion {
		return nil, coreipc.ErrProtocol
	}
	alive, err := r.Alive()
	if err != nil {
		return nil, err
	}
	if !alive {
		// Only an unowned record can be removed. A successor publishing
		// concurrently already owns this lock and cannot lose its record.
		lock, err := AcquireInstanceLock(instanceID)
		if errors.Is(err, ErrAlreadyRunning) {
			return nil, ErrUnavailable
		}
		if err != nil {
			return nil, err
		}
		if err := lock.Close(); err != nil {
			return nil, err
		}
		return nil, ErrNotRunning
	}
	if r.ExePath == "" || r.Endpoint == "" || r.AppVersion == "" {
		return nil, coreipc.ErrProtocol
	}
	expected := coreipc.Peer{Role: "core", PID: int(r.PID)}
	if runtime.GOOS == "windows" {
		expected.CreateTime100ns = r.CreateTime100ns
	}
	cfg := coreipc.Config{Role: "cli", Token: r.Token, Expected: expected}
	conn, err := cfg.Dial(ctx, r.Endpoint)
	if err != nil {
		return nil, err
	}
	c := &Client{conn: conn, ExePath: r.ExePath}
	if err := conn.Call(ctx, ping, nil, &c.Info); err != nil {
		conn.Close()
		return nil, err
	}
	if c.Info.Identity != r.Identity || c.Info.AppVersion != r.AppVersion {
		conn.Close()
		return nil, coreipc.ErrAuth
	}
	return c, nil
}

func (c *Client) SecondInstance(ctx context.Context, req SecondInstance) error {
	return c.conn.Call(ctx, secondInstance, req, nil)
}

func (c *Client) CloseVM(ctx context.Context, name string) error {
	return c.conn.Call(ctx, closeVM, closeRequest{Name: name, DataRoot: c.Info.DataRoot}, nil)
}

// PrepareUpdate consumes the connection on success. A structured denial
// survives IPC without classifying an arbitrary error by its message.
func (c *Client) PrepareUpdate(ctx context.Context) (UpdateTarget, error) {
	var target UpdateTarget
	req := updateRequest{AppVersion: c.Info.AppVersion, DataRoot: c.Info.DataRoot}
	if err := c.conn.Call(ctx, prepareUpdate, req, &target); err != nil {
		return UpdateTarget{}, err
	}
	if target.Blocked {
		return UpdateTarget{}, ErrUpdateBlockedByNativeSession
	}
	defer c.Close()
	if target.CorePID != c.Info.PID || target.CoreCreateTime != c.Info.CreateTime100ns || target.Confirmation == "" {
		return UpdateTarget{}, coreipc.ErrAuth
	}
	if err := c.conn.Call(ctx, confirmUpdate, target.Confirmation, nil); err != nil {
		return UpdateTarget{}, err
	}
	target.Confirmation = ""
	return target, nil
}
