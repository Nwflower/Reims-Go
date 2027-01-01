package fyrun

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ControlEndpoint returns a deterministic local IPC endpoint for a managed
// FyRun macOS VM directory.
func ControlEndpoint(vmDir string) string {
	clean := filepath.Clean(vmDir)
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	if runtime.GOOS == "windows" {
		sum := sha256.Sum256([]byte(strings.ToLower(clean)))
		return `\\.\pipe\reims-fyrun-` + hex.EncodeToString(sum[:8])
	}
	return filepath.Join(clean, "fyrun.sock")
}

// ControlFlagValue formats endpoint for FyRun's --control flag.
func ControlFlagValue(endpoint string) string {
	if runtime.GOOS == "windows" {
		return "pipe:" + endpoint
	}
	return "unix:" + endpoint
}

type rpcRequest struct {
	ID     int    `json:"id"`
	Method string `json:"method"`
	Params any    `json:"params,omitempty"`
}

type rpcResponse struct {
	ID     int             `json:"id"`
	Event  string          `json:"event"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// errRPCUnsupported marks calls the active execution engine does not implement.
var errRPCUnsupported = errors.New("FyRun engine does not support this operation")

func callRPC(ctx context.Context, endpoint, method string, params any) (json.RawMessage, error) {
	conn, err := dialControl(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	return callRPCOnConn(ctx, conn, method, params)
}

func callRPCOnConn(ctx context.Context, conn net.Conn, method string, params any) (json.RawMessage, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(5 * time.Second)
	}
	_ = conn.SetDeadline(deadline)
	line, err := json.Marshal(rpcRequest{ID: 1, Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	line = append(line, '\n')
	if _, err := conn.Write(line); err != nil {
		return nil, err
	}
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 4096), 64*1024)
	for scanner.Scan() {
		var resp rpcResponse
		if err := json.Unmarshal(scanner.Bytes(), &resp); err != nil {
			continue
		}
		if resp.ID != 1 {
			continue
		}
		if resp.Error != nil {
			err := fmt.Errorf("fyrun rpc %s (%s): %s", method, resp.Error.Code, resp.Error.Message)
			if resp.Error.Code == "E_UNSUPPORTED" {
				return nil, fmt.Errorf("%w: %w", errRPCUnsupported, err)
			}
			return nil, err
		}
		return resp.Result, nil
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("fyrun control stream closed before reply")
}
