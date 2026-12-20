package qmp

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"sync"
	"testing"
)

func startMockQMPServer(t *testing.T, handler func(cmd string, args map[string]any) (any, *commandError)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock QMP: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = c.Write([]byte(`{"QMP":{"version":{"qemu":{"major":11}}}}` + "\n"))
				sc := bufio.NewScanner(c)
				for sc.Scan() {
					var req struct {
						Execute   string         `json:"execute"`
						Arguments map[string]any `json:"arguments"`
					}
					if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
						return
					}
					if req.Execute == "qmp_capabilities" {
						_, _ = c.Write([]byte(`{"return":{}}` + "\n"))
						continue
					}
					ret, cmdErr := handler(req.Execute, req.Arguments)
					var resp map[string]any
					if cmdErr != nil {
						resp = map[string]any{"error": cmdErr}
					} else {
						if ret == nil {
							ret = map[string]any{}
						}
						resp = map[string]any{"return": ret}
					}
					b, _ := json.Marshal(resp)
					_, _ = c.Write(append(b, '\n'))
				}
			}(conn)
		}
	}()
	return ln.Addr().String()
}

func TestSupportsUSBRedir(t *testing.T) {
	addr := startMockQMPServer(t, func(cmd string, _ map[string]any) (any, *commandError) {
		if cmd == "qom-list-types" {
			return []map[string]string{{"name": "usb-kbd"}, {"name": "usb-redir"}}, nil
		}
		return nil, nil
	})
	conn, err := Dial(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()

	ok, err := conn.SupportsUSBRedir()
	if err != nil || !ok {
		t.Fatalf("SupportsUSBRedir() = %v, %v; want true, nil", ok, err)
	}
}

func TestAttachUSBRedirRollbackOnDeviceAddError(t *testing.T) {
	var mu sync.Mutex
	var cmds []string
	addr := startMockQMPServer(t, func(cmd string, _ map[string]any) (any, *commandError) {
		mu.Lock()
		cmds = append(cmds, cmd)
		mu.Unlock()
		if cmd == "device_add" {
			return nil, &commandError{Class: "GenericError", Desc: "bus xhci.0 full"}
		}
		return map[string]any{}, nil
	})

	conn, err := Dial(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()

	if err := conn.AttachUSBRedir("ch1", "dev1", 12345); err == nil {
		t.Fatal("expected error from device_add failure")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(cmds) != 3 || cmds[0] != "chardev-add" || cmds[1] != "device_add" || cmds[2] != "chardev-remove" {
		t.Fatalf("unexpected QMP command sequence: %v", cmds)
	}
}

func TestAttachAndDetachUSBRedir(t *testing.T) {
	var mu sync.Mutex
	var cmds []string
	addr := startMockQMPServer(t, func(cmd string, _ map[string]any) (any, *commandError) {
		mu.Lock()
		cmds = append(cmds, cmd)
		mu.Unlock()
		return map[string]any{}, nil
	})

	conn, err := Dial(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()

	if err := conn.AttachUSBRedir("ch1", "dev1", 12345); err != nil {
		t.Fatalf("AttachUSBRedir: %v", err)
	}
	if err := conn.DetachUSBRedir("ch1", "dev1"); err != nil {
		t.Fatalf("DetachUSBRedir: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	want := []string{"chardev-add", "device_add", "device_del", "chardev-remove"}
	if len(cmds) != len(want) {
		t.Fatalf("got cmds %v, want %v", cmds, want)
	}
	for i := range want {
		if cmds[i] != want[i] {
			t.Fatalf("cmd[%d]=%s, want %s", i, cmds[i], want[i])
		}
	}
}

func TestHasHotpluggedFIDO(t *testing.T) {
	addr := startMockQMPServer(t, func(cmd string, _ map[string]any) (any, *commandError) {
		if cmd == "qom-list" {
			return []map[string]string{
				{"name": "kbd"},
				{"name": "reims_fido_1050_0406"},
			}, nil
		}
		return nil, nil
	})
	conn, err := Dial(context.Background(), "tcp", addr)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer conn.Close()

	has, err := conn.HasHotpluggedFIDO()
	if err != nil || !has {
		t.Fatalf("HasHotpluggedFIDO() = %v, %v; want true, nil", has, err)
	}
}
