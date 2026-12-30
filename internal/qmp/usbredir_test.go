package qmp

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockQMPCmd struct {
	Execute   string         `json:"execute"`
	Arguments map[string]any `json:"arguments"`
}

func startMockQMPServer(t *testing.T, handler func(cmd mockQMPCmd) map[string]any) (string, *[]mockQMPCmd, *sync.Mutex) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var mu sync.Mutex
	var cmds []mockQMPCmd
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(nc net.Conn) {
				defer nc.Close()
				_, _ = nc.Write([]byte(`{"QMP":{"version":{"qemu":{"major":11,"minor":1,"micro":90}},"capabilities":[]}}` + "\n"))
				sc := bufio.NewScanner(nc)
				for sc.Scan() {
					var cmd mockQMPCmd
					if err := json.Unmarshal(sc.Bytes(), &cmd); err != nil {
						return
					}
					mu.Lock()
					cmds = append(cmds, cmd)
					mu.Unlock()
					var reply map[string]any
					if cmd.Execute == "qmp_capabilities" {
						reply = map[string]any{"return": map[string]any{}}
					} else {
						reply = handler(cmd)
					}
					b, _ := json.Marshal(reply)
					_, _ = nc.Write(append(b, '\n'))
				}
			}(conn)
		}
	}()
	return ln.Addr().String(), &cmds, &mu
}

func TestAttachUSBRedir(t *testing.T) {
	addr, cmds, mu := startMockQMPServer(t, func(cmd mockQMPCmd) map[string]any {
		return map[string]any{"return": map[string]any{}}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	c, err := Dial(ctx, "tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()

	if err := c.AttachUSBRedir(ctx, "reims-webcam-ch", "reims-webcam-dev", "127.0.0.1", 12345, "xhci.0"); err != nil {
		t.Fatalf("AttachUSBRedir: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(*cmds) != 3 {
		t.Fatalf("expected 3 commands (caps, chardev-add, device_add), got %d: %+v", len(*cmds), *cmds)
	}
	chCmd := (*cmds)[1]
	if chCmd.Execute != "chardev-add" {
		t.Fatalf("expected chardev-add, got %s", chCmd.Execute)
	}
	backend := chCmd.Arguments["backend"].(map[string]any)
	data := backend["data"].(map[string]any)
	if data["nodelay"] != true {
		t.Fatalf("expected nodelay=true, got %v", data["nodelay"])
	}
	if data["server"] != false {
		t.Fatalf("expected server=false, got %v", data["server"])
	}
	devCmd := (*cmds)[2]
	if devCmd.Execute != "device_add" {
		t.Fatalf("expected device_add, got %s", devCmd.Execute)
	}
	if devCmd.Arguments["driver"] != "usb-redir" || devCmd.Arguments["bus"] != "xhci.0" || devCmd.Arguments["chardev"] != "reims-webcam-ch" || devCmd.Arguments["streams"] != false {
		t.Fatalf("unexpected device_add args: %+v", devCmd.Arguments)
	}
}

func TestAttachUSBRedirUnix(t *testing.T) {
	addr, cmds, mu := startMockQMPServer(t, func(cmd mockQMPCmd) map[string]any {
		return map[string]any{"return": map[string]any{}}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	c, err := Dial(ctx, "tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()

	if err := c.AttachUSBRedirUnix(ctx, "ch-unix", "dev-unix", "/tmp/usbredir.sock", "xhci.0"); err != nil {
		t.Fatalf("AttachUSBRedirUnix: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(*cmds) != 3 {
		t.Fatalf("expected 3 commands, got %d", len(*cmds))
	}
	backend := (*cmds)[1].Arguments["backend"].(map[string]any)
	data := backend["data"].(map[string]any)
	addrArg := data["addr"].(map[string]any)
	if addrArg["type"] != "unix" {
		t.Fatalf("expected unix socket addr type, got %v", addrArg["type"])
	}
}

func TestAttachUSBRedirRollbackOnDeviceAddFailure(t *testing.T) {
	addr, cmds, mu := startMockQMPServer(t, func(cmd mockQMPCmd) map[string]any {
		if cmd.Execute == "device_add" {
			return map[string]any{"error": map[string]any{"class": "GenericError", "desc": "Bus 'xhci.0' not found"}}
		}
		return map[string]any{"return": map[string]any{}}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	c, err := Dial(ctx, "tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()

	err = c.AttachUSBRedir(ctx, "ch1", "dev1", "127.0.0.1", 12345, "xhci.0")
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected device_add error, got %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(*cmds) != 4 || (*cmds)[3].Execute != "chardev-remove" || (*cmds)[3].Arguments["id"] != "ch1" {
		t.Fatalf("expected chardev-remove rollback, got %+v", *cmds)
	}
}

func TestDetachUSBRedirIgnoresNotFoundAndVerifiesRemoval(t *testing.T) {
	addr, cmds, mu := startMockQMPServer(t, func(cmd mockQMPCmd) map[string]any {
		switch cmd.Execute {
		case "device_del":
			return map[string]any{"error": map[string]any{"class": "DeviceNotFound", "desc": "Device 'dev1' not found"}}
		case "chardev-remove":
			return map[string]any{"error": map[string]any{"class": "GenericError", "desc": "Chardev 'ch1' not found"}}
		case "query-chardev":
			return map[string]any{"return": []map[string]any{{"label": "qmp0"}}}
		default:
			return map[string]any{"return": map[string]any{}}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	c, err := Dial(ctx, "tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()

	if err := c.DetachUSBRedir(ctx, "ch1", "dev1"); err != nil {
		t.Fatalf("DetachUSBRedir should ignore not found errors and verify removal, got %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(*cmds) != 4 || (*cmds)[1].Execute != "device_del" || (*cmds)[2].Execute != "chardev-remove" || (*cmds)[3].Execute != "query-chardev" {
		t.Fatalf("expected device_del, chardev-remove, query-chardev, got %+v", *cmds)
	}
}

func TestDetachUSBRedirRetriesBusyChardev(t *testing.T) {
	var removeCalls int
	var muCalls sync.Mutex
	addr, cmds, mu := startMockQMPServer(t, func(cmd mockQMPCmd) map[string]any {
		switch cmd.Execute {
		case "chardev-remove":
			muCalls.Lock()
			removeCalls++
			n := removeCalls
			muCalls.Unlock()
			if n <= 2 {
				return map[string]any{"error": map[string]any{"class": "GenericError", "desc": "Chardev 'ch1' is busy"}}
			}
			return map[string]any{"return": map[string]any{}}
		case "query-chardev":
			return map[string]any{"return": []map[string]any{}}
		default:
			return map[string]any{"return": map[string]any{}}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	c, err := Dial(ctx, "tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()

	if err := c.DetachUSBRedir(ctx, "ch1", "dev1"); err != nil {
		t.Fatalf("DetachUSBRedir should retry busy chardev, got %v", err)
	}

	muCalls.Lock()
	gotRemove := removeCalls
	muCalls.Unlock()
	if gotRemove != 3 {
		t.Fatalf("expected 3 chardev-remove attempts, got %d", gotRemove)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(*cmds) != 6 {
		t.Fatalf("expected 6 QMP commands (caps, device_del, 3x chardev-remove, query-chardev), got %d: %+v", len(*cmds), *cmds)
	}
}

func TestDetachUSBRedirFailsWhenChardevStillPresent(t *testing.T) {
	addr, _, _ := startMockQMPServer(t, func(cmd mockQMPCmd) map[string]any {
		if cmd.Execute == "query-chardev" {
			return map[string]any{"return": []map[string]any{{"label": "ch1"}}}
		}
		return map[string]any{"return": map[string]any{}}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	c, err := Dial(ctx, "tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()

	err = c.DetachUSBRedir(ctx, "ch1", "dev1")
	if err == nil || !strings.Contains(err.Error(), "still present") {
		t.Fatalf("expected error when chardev remains present, got %v", err)
	}
}
