package qmp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func startMockUSBRedirQMP(t *testing.T, handler func(cmd string, args map[string]any) (any, *commandError)) (*Conn, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock qmp: %v", err)
	}
	go func() {
		server, err := ln.Accept()
		if err != nil {
			return
		}
		defer server.Close()
		_, _ = server.Write([]byte(`{"QMP":{"version":{"qemu":{"major":11,"minor":1,"micro":0},"package":""},"capabilities":[]}}` + "\n"))
		sc := bufio.NewScanner(server)
		for sc.Scan() {
			var req struct {
				Execute   string         `json:"execute"`
				Arguments map[string]any `json:"arguments"`
			}
			if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
				return
			}
			if req.Execute == "qmp_capabilities" {
				_, _ = server.Write([]byte(`{"return":{}}` + "\n"))
				continue
			}
			ret, cmdErr := handler(req.Execute, req.Arguments)
			var resp []byte
			if cmdErr != nil {
				resp, _ = json.Marshal(map[string]any{"error": map[string]string{"class": cmdErr.Class, "desc": cmdErr.Desc}})
			} else {
				if ret == nil {
					ret = map[string]any{}
				}
				resp, _ = json.Marshal(map[string]any{"return": ret})
			}
			_, _ = server.Write(append(resp, '\n'))
		}
	}()
	c, err := Dial(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		_ = ln.Close()
		t.Fatalf("Dial mock qmp: %v", err)
	}
	return c, func() {
		_ = c.Close()
		_ = ln.Close()
	}
}

func TestUSBRedirDialVerifiedRequiresVerifier(t *testing.T) {
	t.Chdir(t.TempDir())
	addr, recorded := startMockQMPOn(t, "unix", SocketPath("."), func(mockQMPReq) (map[string]any, bool) {
		return map[string]any{"return": []any{}}, false
	})
	ep := VMEndpoint{Socket: addr}
	if c, err := ep.DialVerified(t.Context()); err == nil || !strings.Contains(err.Error(), "VMEndpoint.Verify") {
		if c != nil {
			c.Close()
		}
		t.Fatalf("missing verifier: got %v", err)
	}

	rejected := errors.New("different VM")
	checks := 0
	ep.Verify = func(net.Conn) error {
		checks++
		return rejected
	}
	if _, err := HasUSBRedirDevicesAt(t.Context(), ep, ""); !errors.Is(err, rejected) || checks != 1 {
		t.Fatalf("rejected peer: err = %v, checks = %d", err, checks)
	}
	if cmds := recorded(); len(cmds) != 0 {
		t.Fatalf("sent commands to unverified peer: %+v", cmds)
	}
}

func TestUSBRedirSupportsAndAttachRollback(t *testing.T) {
	var calls []string
	c, cleanup := startMockUSBRedirQMP(t, func(cmd string, args map[string]any) (any, *commandError) {
		calls = append(calls, cmd)
		switch cmd {
		case "qom-list-types":
			return []map[string]string{{"name": "usb-kbd"}, {"name": "usb-redir"}}, nil
		case "chardev-add":
			return map[string]any{}, nil
		case "device_add":
			return nil, &commandError{Class: "GenericError", Desc: "no free USB port"}
		case "chardev-remove":
			return map[string]any{}, nil
		default:
			return map[string]any{}, nil
		}
	})
	defer cleanup()

	ok, err := c.SupportsUSBRedir(context.Background())
	if err != nil || !ok {
		t.Fatalf("SupportsUSBRedir = (%v, %v), want (true, nil)", ok, err)
	}

	streams := false
	err = c.AttachUSBRedir(context.Background(), USBRedirSpec{
		ChardevID: "ch0",
		DeviceID:  "reims_fido_0",
		Port:      12345,
		Bus:       "xhci.0",
		Streams:   &streams,
	})
	if err == nil {
		t.Fatal("expected device_add error")
	}
	want := []string{"qom-list-types", "chardev-add", "device_add", "chardev-remove"}
	if len(calls) != len(want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	for i := range want {
		if calls[i] != want[i] {
			t.Fatalf("calls[%d] = %q, want %q", i, calls[i], want[i])
		}
	}
}

func TestUSBRedirRejectsNonLoopbackHost(t *testing.T) {
	c, cleanup := startMockUSBRedirQMP(t, func(string, map[string]any) (any, *commandError) {
		return map[string]any{}, nil
	})
	defer cleanup()

	err := c.AttachUSBRedir(context.Background(), USBRedirSpec{
		ChardevID: "ch0",
		DeviceID:  "dev0",
		Host:      "0.0.0.0",
		Port:      12345,
	})
	if err == nil {
		t.Fatal("expected non-loopback host to be rejected")
	}
}

func TestUSBRedirDetachBusyRetryAndListAndChardevConnected(t *testing.T) {
	removeAttempts := 0
	c, cleanup := startMockUSBRedirQMP(t, func(cmd string, args map[string]any) (any, *commandError) {
		switch cmd {
		case "qom-list":
			if args["path"] == "/machine/peripheral-anon" {
				return []map[string]string{
					{"name": "device[0]", "type": "child<usb-redir>"},
				}, nil
			}
			return []map[string]string{
				{"name": "kbd", "type": "child<usb-kbd>"},
				{"name": "reims_fido_1050_0406", "type": "child<usb-redir>"},
				{"name": "reims_webcam_0", "type": "child<usb-redir>"},
			}, nil
		case "query-chardev":
			return []map[string]string{
				{"label": "ch_live", "filename": "tcp:127.0.0.1:50000 <-> 127.0.0.1:50001"},
				{"label": "ch_dead", "filename": "disconnected:tcp:127.0.0.1:50002"},
			}, nil
		case "device_del":
			return map[string]any{}, nil
		case "chardev-remove":
			removeAttempts++
			if removeAttempts == 1 {
				return nil, &commandError{Class: "GenericError", Desc: "Chardev 'ch0' is busy"}
			}
			return nil, &commandError{Class: "GenericError", Desc: "Chardev 'ch0' not found"}
		default:
			return map[string]any{}, nil
		}
	})
	defer cleanup()

	all, err := c.ListUSBRedirDevices(context.Background(), "")
	if err != nil || len(all) != 3 {
		t.Fatalf("ListUSBRedirDevices('') = (%v, %v), want 3 items (2 named + 1 anon)", all, err)
	}
	fidoOnly, err := c.ListUSBRedirDevices(context.Background(), "reims_fido_")
	if err != nil || len(fidoOnly) != 1 || fidoOnly[0] != "reims_fido_1050_0406" {
		t.Fatalf("ListUSBRedirDevices('reims_fido_') = (%v, %v)", fidoOnly, err)
	}

	live, err := c.IsChardevConnected(context.Background(), "ch_live")
	if err != nil || !live {
		t.Fatalf("IsChardevConnected(ch_live) = (%v, %v), want (true, nil)", live, err)
	}
	dead, err := c.IsChardevConnected(context.Background(), "ch_dead")
	if err != nil || dead {
		t.Fatalf("IsChardevConnected(ch_dead) = (%v, %v), want (false, nil)", dead, err)
	}

	if err := c.DetachUSBRedir(context.Background(), "ch0", "reims_other"); err != nil {
		t.Fatalf("DetachUSBRedir: %v", err)
	}
	if removeAttempts != 2 {
		t.Fatalf("removeAttempts = %d, want 2 (busy retry then not-found)", removeAttempts)
	}
}

func TestUSBRedirDetachIgnoresPrefixSibling(t *testing.T) {
	c, cleanup := startMockUSBRedirQMP(t, func(cmd string, args map[string]any) (any, *commandError) {
		switch cmd {
		case "device_del":
			return map[string]any{}, nil
		case "qom-list":
			if args["path"] != "/machine/peripheral" {
				t.Errorf("unexpected qom-list path: %v", args["path"])
			}
			// Target "usbredir-fido" is gone, while longer-prefix sibling "usbredir-fido2" remains.
			return []map[string]string{
				{"name": "usbredir-fido2", "type": "child<usb-redir>"},
			}, nil
		case "chardev-remove":
			return map[string]any{}, nil
		default:
			return map[string]any{}, nil
		}
	})
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := c.DetachUSBRedir(ctx, "ch_fido", "usbredir-fido"); err != nil {
		t.Fatalf("DetachUSBRedir with prefix sibling: %v", err)
	}
}

func TestUSBRedirWithRealQEMU(t *testing.T) {
	qemuPath := os.Getenv("REIMS_QEMU_PATH")
	if qemuPath == "" {
		t.Skip("REIMS_QEMU_PATH not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen loopback: %v", err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		<-ctx.Done()
	}()
	port := ln.Addr().(*net.TCPAddr).Port

	qmpSock := filepath.Join(t.TempDir(), "qmp.sock")
	cmd := exec.CommandContext(ctx, qemuPath,
		"-machine", "q35",
		"-m", "128",
		"-display", "none",
		"-nodefaults",
		"-device", "qemu-xhci,id=xhci",
		"-S",
		"-qmp", "unix:"+qmpSock+",server=on,wait=off",
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start qemu: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	var c *Conn
	for range 50 {
		c, err = Dial(ctx, "unix", qmpSock)
		if err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial qmp: %v", err)
	}
	defer c.Close()

	supported, err := c.SupportsUSBRedir(ctx)
	if err != nil || !supported {
		t.Fatalf("SupportsUSBRedir = (%v, %v), want (true, nil)", supported, err)
	}

	spec := USBRedirSpec{
		ChardevID: "ch_base_test",
		DeviceID:  "reims_usbredir_test",
		Port:      port,
		Bus:       "xhci.0",
	}
	if err := c.AttachUSBRedir(ctx, spec); err != nil {
		t.Fatalf("AttachUSBRedir: %v", err)
	}
	ep := VMEndpoint{
		Socket: qmpSock,
		Verify: func(net.Conn) error { return nil },
	}
	has, err := c.HasUSBRedirDevices(ctx, "")
	if err != nil || !has {
		t.Fatalf("HasUSBRedirDevices = (%v, %v), want (true, nil)", has, err)
	}
	connected, err := c.IsChardevConnected(ctx, spec.ChardevID)
	if err != nil || !connected {
		t.Fatalf("IsChardevConnected = (%v, %v), want (true, nil)", connected, err)
	}
	if err := c.DetachUSBRedir(ctx, spec.ChardevID, spec.DeviceID); err != nil {
		t.Fatalf("DetachUSBRedir: %v", err)
	}
	hasAfter, err := c.HasUSBRedirDevices(ctx, "")
	if err != nil || hasAfter {
		t.Fatalf("HasUSBRedirDevices after detach = (%v, %v), want (false, nil)", hasAfter, err)
	}

	// Verify AF_UNIX socket backend + DialVerified + HasUSBRedirDevicesAt.
	unixSock := filepath.Join(t.TempDir(), "u.sock")
	uln, err := net.Listen("unix", unixSock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer uln.Close()
	go func() {
		conn, err := uln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		<-ctx.Done()
	}()
	unixSpec := USBRedirSpec{
		ChardevID:  "ch_unix_test",
		DeviceID:   "reims_usbredir_unix",
		SocketPath: unixSock,
		Bus:        "xhci.0",
	}
	if err := c.AttachUSBRedir(ctx, unixSpec); err != nil {
		t.Fatalf("AttachUSBRedir (unix): %v", err)
	}
	_ = c.Close()

	hasViaEp, err := HasUSBRedirDevicesAt(ctx, ep, "")
	if err != nil || !hasViaEp {
		t.Fatalf("HasUSBRedirDevicesAt = (%v, %v), want (true, nil)", hasViaEp, err)
	}
	vc, err := ep.DialVerified(ctx)
	if err != nil {
		t.Fatalf("DialVerified: %v", err)
	}
	defer vc.Close()
	if err := vc.DetachUSBRedir(ctx, unixSpec.ChardevID, unixSpec.DeviceID); err != nil {
		t.Fatalf("DetachUSBRedir (unix): %v", err)
	}
}
