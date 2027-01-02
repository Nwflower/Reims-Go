package control

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Nwflower/reims-go/internal/privsock"
)

const MaxFrameBytes = 8 << 20

var (
	// ErrHostShuttingDown is returned to control clients when the host has begun
	// draining or shutting down and no longer accepts new requests.
	ErrHostShuttingDown = errors.New("host_shutting_down")
	// ErrHostNotReady is returned while the host is reloading plugins or has no
	// active plugin runtime ready to serve the request.
	ErrHostNotReady = errors.New("not_ready")
)

// HostPluginID and ChannelAutoInstall identify the internal desktop-host
// control channel used by CLI subcommands (such as `vm autoinstall status`,
// `resume`, `stop`, and `diagnostic`) to operate on the running desktop app's
// live state over the same user-scoped Windows named pipe.
const (
	HostPluginID       = "__reims_host__"
	ChannelAutoInstall = "autoinstall"
)

// AutoInstallRequest carries one CLI-to-desktop auto-install operation.
type AutoInstallRequest struct {
	Action   string `json:"action"` // status | resume | stop | diagnostic
	DataRoot string `json:"data_root,omitempty"`
	PluginID string `json:"plugin_id,omitempty"`
	DriverID string `json:"driver_id,omitempty"`
	VMName   string `json:"vm_name,omitempty"`
}

// Call sends a single request frame over the local desktop control channel,
// closes input cleanly, and decodes the response payload into out (if non-nil).
func Call(ctx context.Context, pluginID, channel string, payload any, out any) error {
	rawMsg, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	conn, err := Dial(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	enc := json.NewEncoder(conn)
	if err := enc.Encode(Request{
		PluginID:  pluginID,
		Channel:   channel,
		Message:   rawMsg,
		RequestID: json.RawMessage("1"),
	}); err != nil {
		return err
	}
	if err := enc.Encode(Request{CloseInput: true}); err != nil {
		return err
	}

	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), MaxFrameBytes)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("desktop control channel closed without response")
	}
	var resp Response
	if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
		return fmt.Errorf("decode desktop control response: %w", err)
	}
	if resp.Error != "" {
		return errors.New(resp.Error)
	}
	if out != nil && len(resp.Message) > 0 && string(resp.Message) != "null" {
		if err := json.Unmarshal(resp.Message, out); err != nil {
			return fmt.Errorf("decode desktop control payload: %w", err)
		}
	}
	return nil
}

const ConnectVersion = 1

// ConnectHello contains no plugin payload. Legacy hosts reject the frame
// before dispatch and keep the connection open for a legacy client.
type ConnectHello struct {
	Version  int    `json:"version"`
	DataRoot string `json:"data_root"`
	Explicit bool   `json:"explicit,omitempty"`
}

type ConnectAck struct {
	Version    int    `json:"version"`
	ControlGen uint64 `json:"control_gen"`
}

const LegacyMissingMessage = "plugin, channel and valid JSON message are required"

var (
	ErrDataRootMismatch = errors.New("data_root_mismatch")
	ErrHostUpgrade      = errors.New("host_upgrade_required")
)

type Request struct {
	Hello      *ConnectHello   `json:"hello,omitempty"`
	PluginID   string          `json:"plugin_id,omitempty"`
	Channel    string          `json:"channel,omitempty"`
	Message    json.RawMessage `json:"message,omitempty"`
	RequestID  json.RawMessage `json:"request_id,omitempty"`
	CloseInput bool            `json:"close_input,omitempty"`
}

type Response struct {
	Ack       *ConnectAck     `json:"ack,omitempty"`
	RequestID json.RawMessage `json:"request_id,omitempty"`
	Message   json.RawMessage `json:"message,omitempty"`
	Error     string          `json:"error,omitempty"`
}

type Handler func(ctx context.Context, pluginID, channel string, message json.RawMessage) (json.RawMessage, error)

// Target names one plugin channel that a control connection used.
type Target struct {
	PluginID string
	Channel  string
}

// Options configures a control server.
//   - InitialGeneration stamps the initial host generation on newly accepted
//     connections atomically inside accept registration (updated via SetGeneration).
//   - OnSessionStart runs once per accepted connection before serveConn begins.
//   - OnSessionEnd runs once per connection after its last in-flight call
//     returns, with the channels it reached (only when at least one channel was
//     used and the connection's generation is still current).
//   - OnSessionClose runs unconditionally once per connection after OnSessionEnd
//     so per-connection metadata never leaks on idle connections.
type Options struct {
	// CheckRoot checks the desktop's current root and generation together.
	CheckRoot         func(string, uint64) error
	InitialGeneration uint64
	OnSessionStart    func(session string)
	OnSessionEnd      func(session string, targets []Target)
	OnSessionClose    func(session string)
}

type sessionKey struct{}
type sessionGenKey struct{}

// WithSession tags ctx with the control connection that issued a call.
func WithSession(ctx context.Context, session string) context.Context {
	return context.WithValue(ctx, sessionKey{}, session)
}

// SessionFrom returns the control connection identifier carried by ctx.
func SessionFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	session, _ := ctx.Value(sessionKey{}).(string)
	return session
}

// WithSessionGen tags ctx with the host generation stamped on the connection
// atomically when it was accepted by the control server.
func WithSessionGen(ctx context.Context, gen uint64) context.Context {
	return context.WithValue(ctx, sessionGenKey{}, gen)
}

// SessionGenFrom returns the host generation carried by ctx, if any.
func SessionGenFrom(ctx context.Context) (uint64, bool) {
	if ctx == nil {
		return 0, false
	}
	gen, ok := ctx.Value(sessionGenKey{}).(uint64)
	return gen, ok
}

func newSessionID() string {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return ""
	}
	return hex.EncodeToString(raw[:])
}

// PipeName gives the desktop process and its CLI clients a deterministic
// endpoint scoped to this installation path and the current user.
func PipeName() string {
	exe, err := os.Executable()
	if err != nil {
		exe = "reims-go"
	}
	return pipeNameForExecutable(exe)
}

func pipeNameForExecutable(exe string) string {
	exeHash, userScope := executableScope(exe)
	if runtime.GOOS != "windows" {
		return privsock.ControlSocketPath(exeHash, userScope)
	}
	return `\\.\pipe\reims-go-control-` + exeHash + "-" + userScope
}

func executableScope(exe string) (exeHash, userScope string) {
	identity := filepath.Clean(exe)
	// Keep both the primary endpoint and all Unix fallback candidates
	// separate from the installed desktop, even for the same executable.
	if os.Getenv("REIMS_GO_FIRST_RUN") == "1" {
		location := os.Getenv("REIMS_GO_LOCATION_FILE")
		if abs, err := filepath.Abs(location); err == nil {
			location = abs
		}
		identity += "\x00first-run\x00" + location
	}
	if runtime.GOOS == "windows" {
		identity = strings.ToLower(identity)
	}
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:8]), currentUserScope()
}
