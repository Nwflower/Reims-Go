// Package coreipc connects same-user desktop processes over authenticated local
// streams. Both ends may call each other, including from inside a handler.
package coreipc

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net"
	"time"
)

const (
	Version          = 1
	handshakeTimeout = 5 * time.Second
)

var ErrAuth = errors.New("coreipc: peer authentication failed")

// Token is a shared session secret. Distribute it out of band, never via argv.
type Token [32]byte

func (t *Token) Generate()       { rand.Read(t[:]) }
func (Token) String() string     { return "[redacted]" }
func (t Token) GoString() string { return t.String() }

type Peer struct {
	PID             int
	CreateTime100ns int64 // Windows FILETIME, zero on Unix
	Role            string
}

// Config is copied at Listen or Dial. Nonzero Expected fields are mandatory.
// Callbacks must honor context cancellation. Handle may call back on conn.
// OnEvent runs serially, independently of RPC dispatch and transport I/O.
type Config struct {
	Token    Token
	Role     string
	Expected Peer
	Handle   func(ctx context.Context, conn *Conn, method string, params json.RawMessage) (any, error)
	OnEvent  func(ctx context.Context, name string, data json.RawMessage)
}

var roles = [...]string{"", "core", "ui", "cli"}

func roleID(role string) byte {
	for i, s := range roles {
		if s == role {
			return byte(i)
		}
	}
	return 255
}

func (cfg Config) valid() bool {
	return cfg.Token != (Token{}) && roleID(cfg.Role) != 255 && roleID(cfg.Expected.Role) != 255
}

type Listener struct {
	raw    net.Listener
	cfg    Config
	ctx    context.Context
	cancel context.CancelFunc
}

// Listen creates a fresh private endpoint. Accept may be called concurrently.
// Each Accept owns one handshake slot and returns on rejection or timeout.
func (cfg Config) Listen() (*Listener, error) {
	if !cfg.valid() {
		return nil, ErrAuth
	}
	raw, err := listenLocal()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Listener{raw, cfg, ctx, cancel}, nil
}

func (l *Listener) Endpoint() string { return l.raw.Addr().String() }

// Close interrupts outstanding accepts and handshakes. Established connections
// belong to the caller.
func (l *Listener) Close() error {
	l.cancel()
	return l.raw.Close()
}

func (l *Listener) Accept() (*Conn, error) {
	raw, err := l.raw.Accept()
	if err != nil {
		return nil, err
	}
	return l.cfg.authenticate(l.ctx, raw, true)
}

func (cfg Config) Dial(ctx context.Context, endpoint string) (*Conn, error) {
	if !cfg.valid() {
		return nil, ErrAuth
	}
	raw, err := dialLocal(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	return cfg.authenticate(ctx, raw, false)
}

func (cfg Config) authenticate(ctx context.Context, raw net.Conn, server bool) (*Conn, error) {
	deadline := time.Now().Add(handshakeTimeout)
	// Inspect the OS handle before installing any callback that can close it.
	peer, err := identify(raw, server)
	want := cfg.Expected
	if err != nil || want.PID != 0 && want.PID != peer.PID ||
		want.CreateTime100ns != 0 && want.CreateTime100ns != peer.CreateTime100ns ||
		raw.SetDeadline(deadline) != nil {
		raw.Close()
		return nil, ErrAuth
	}
	stop := context.AfterFunc(ctx, func() { raw.Close() })
	peer.Role, err = cfg.handshake(raw, server)
	if !stop() || ctx.Err() != nil || err != nil || raw.SetDeadline(time.Time{}) != nil {
		raw.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrAuth
	}
	return newConn(raw, cfg, peer), nil
}

// Each side proves knowledge of the token without transmitting or echoing
// it. Bind both fresh nonces, versions, roles and direction to each proof.
// Server hello -> client hello + proof -> server proof.
type hello [34]byte

func (cfg Config) handshake(raw net.Conn, server bool) (string, error) {
	local := hello{Version, roleID(cfg.Role)}
	rand.Read(local[2:])
	var remote hello
	if server {
		if _, err := raw.Write(local[:]); err != nil {
			return "", err
		}
	}
	if _, err := io.ReadFull(raw, remote[:]); err != nil || remote[0] != Version || int(remote[1]) >= len(roles) {
		return "", ErrAuth
	}
	role := roles[remote[1]]
	if cfg.Expected.Role != "" && role != cfg.Expected.Role {
		return "", ErrAuth
	}
	srv, cli := local, remote
	if !server {
		srv, cli = remote, local
	}
	proof := func(direction string) []byte {
		m := hmac.New(sha256.New, cfg.Token[:])
		m.Write([]byte(direction))
		m.Write(srv[:])
		m.Write(cli[:])
		return m.Sum(nil)
	}
	send, check := "server", "client"
	if !server {
		send, check = check, send
		if _, err := raw.Write(append(local[:], proof(send)...)); err != nil {
			return "", err
		}
	}
	var got [sha256.Size]byte
	if _, err := io.ReadFull(raw, got[:]); err != nil || subtle.ConstantTimeCompare(got[:], proof(check)) != 1 {
		return "", ErrAuth
	}
	if server {
		if _, err := raw.Write(proof(send)); err != nil {
			return "", err
		}
	}
	return role, nil
}
