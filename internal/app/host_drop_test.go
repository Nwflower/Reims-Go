package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/guesttools"
)

func TestValidateHostDropPath(t *testing.T) {
	for _, raw := range []string{"", "  ", "relative", `\\server\share`, "//server/share", `\\?\C:\foo`, `\\.\pipe\x`, "a\x00b"} {
		if _, err := validateHostDropPath(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		link := filepath.Join(dir, "link")
		if err := os.Symlink(dir, link); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if _, err := validateHostDropPath(link); err == nil {
			t.Fatal("accepted symlink")
		}
	})
}

func TestHostDropUniqueDelivery(t *testing.T) {
	srv := guesttools.NewTransportServer(nil)
	if _, err := srv.Start(-1); err != nil {
		t.Fatal(err)
	}
	defer srv.Close(context.Background())
	srv.RegisterVM(guesttools.VMConfig{VMName: "mac", Token: "guest"})
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}, guestTools: srv}
	dir := a.vmSharedDir("mac")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	first := filepath.Join(t.TempDir(), "demo.txt")
	second := filepath.Join(t.TempDir(), "demo.txt")
	write(first, "one")
	write(second, "two")
	write(filepath.Join(dir, "demo.txt"), "original")
	skip := t.TempDir()
	res, err := a.handleHostDrop("mac", "mac", guesttools.HostDropRequest{Paths: []string{first, skip, second}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Delivered, []string{"demo (1).txt", "demo (2).txt"}) ||
		!reflect.DeepEqual(res.Skipped, []string{filepath.Base(skip)}) || len(res.DropID) != 32 || res.Mode != "l1_share" {
		t.Fatalf("unexpected result: %+v", res)
	}
	for name, want := range map[string]string{"demo.txt": "original", "demo (1).txt": "one", "demo (2).txt": "two"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(data) != want {
			t.Errorf("%s: got %q, err %v", name, data, err)
		}
	}
}

func TestHostDropL2QueueAndCleanup(t *testing.T) {
	a, cfg, request := queuedDropFixture(t)
	key := driver.NewVMRef(cfg.DriverID, cfg.VMName).Key()
	src := filepath.Join(t.TempDir(), "demo.txt")
	if err := os.WriteFile(src, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"pasted", "placed", "cancelled", "failed"} {
		res, err := a.handleHostDrop(key, cfg.VMName, guesttools.HostDropRequest{Paths: []string{src}})
		if err != nil || res.Mode != "l2_webdav" || !reflect.DeepEqual(res.Delivered, []string{"demo.txt"}) {
			t.Fatalf("drop %+v: %v", res, err)
		}
		var ev guesttools.DropEvent
		if err := json.Unmarshal(request("GET", "/v1/drop-events?wait=0", "", 200), &ev); err != nil ||
			ev.DropID != res.DropID || ev.Kind != "files" || !ev.WebDAVDrop ||
			!reflect.DeepEqual(ev.Items, res.Delivered) || !reflect.DeepEqual(ev.TargetPaths, res.Delivered) {
			t.Fatalf("event %+v: %v", ev, err)
		}
		requireEmptyDropDir(t, a.vmSharedDir(cfg.VMName))
		dav := "/dav-drop/mac/" + ev.DropID + "/demo.txt"
		file := "/v1/drop-file?drop_id=" + ev.DropID + "&path=demo.txt"
		for _, route := range []string{dav, file} {
			if data := request("GET", route, "", 200); string(data) != "new" {
				t.Fatalf("%s: %q", route, data)
			}
		}
		body := fmt.Sprintf(`{"drop_id":%q,"status":%q,"target_kind":"share"}`, ev.DropID, status)
		request("POST", "/v1/drop-events/ack", body, 200)
		if status == "pasted" {
			if data := request("GET", dav, "", 200); string(data) != "new" {
				t.Fatalf("after paste: %q", data)
			}
		} else {
			request("GET", dav, "", 404)
		}
	}
}

func queuedDropFixture(t *testing.T) (*App, guesttools.VMConfig, func(string, string, string, int) []byte) {
	t.Helper()
	srv := guesttools.NewServer(nil)
	port, err := srv.Start(-1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close(context.Background()) })
	cfg := guesttools.VMConfig{VMName: "mac", Token: "guest"}
	srv.RegisterVM(cfg)
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}, guestTools: srv}
	srv.SetDropAckHandler(a.handleHostDropAck)
	const path = "/v1/drop-events"
	request := func(method, route, body string, status int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, route), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(route, "/dav-drop/") {
			req.SetBasicAuth(cfg.VMName, cfg.Token)
		} else {
			req.Header.Set("Authorization", "Bearer "+cfg.Token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status {
			t.Fatalf("response %d %q: %v", resp.StatusCode, data, err)
		}
		return data
	}
	request("GET", path+"?wait=0", "", 204)
	return a, cfg, request
}

func TestHostDropRecursiveFolder(t *testing.T) {
	a, cfg, request := queuedDropFixture(t)
	shared := a.vmSharedDir(cfg.VMName)
	src := filepath.Join(t.TempDir(), "MyFolder")
	empty := filepath.Join(t.TempDir(), "empty")
	for _, dir := range []string{filepath.Join(src, "sub"), empty} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{filepath.Join(src, "a.txt"), filepath.Join(src, "sub", "b.txt")} {
		if err := os.WriteFile(file, []byte(filepath.Base(file)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	key := driver.NewVMRef(cfg.DriverID, cfg.VMName).Key()
	res, err := a.handleHostDrop(key, cfg.VMName, guesttools.HostDropRequest{Paths: []string{src, empty}})
	want := []string{"MyFolder", "empty"}
	if err != nil || res.Mode != "l2_webdav" || !reflect.DeepEqual(res.Delivered, want) {
		t.Fatalf("result %+v: %v", res, err)
	}
	var event guesttools.DropEvent
	if err := json.Unmarshal(request("GET", "/v1/drop-events?wait=0", "", 200), &event); err != nil ||
		event.Kind != "files" || !event.WebDAVDrop || event.DropID != res.DropID ||
		!reflect.DeepEqual(event.Items, want) || !reflect.DeepEqual(event.TargetPaths, want) {
		t.Fatalf("event %+v: %v", event, err)
	}
	requireEmptyDropDir(t, shared)
	for _, item := range []string{"MyFolder/a.txt", "MyFolder/sub/b.txt"} {
		for _, route := range []string{
			"/dav-drop/mac/" + res.DropID + "/" + item,
			"/v1/drop-file?drop_id=" + res.DropID + "&path=" + item,
		} {
			if data := request("GET", route, "", 200); string(data) != filepath.Base(item) {
				t.Fatalf("%s: %q", route, data)
			}
		}
	}
}

func requireEmptyDropDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if (err != nil && !os.IsNotExist(err)) || len(entries) != 0 {
		t.Fatalf("unexpected ReimsShare contents %v: %v", entries, err)
	}
}

func TestHostDropText(t *testing.T) {
	a, cfg, request := queuedDropFixture(t)
	key := driver.NewVMRef(cfg.DriverID, cfg.VMName).Key()
	const value = "https://example.com"
	res, err := a.handleHostDrop(key, cfg.VMName, guesttools.HostDropRequest{Text: value})
	if err != nil || res.Mode != "l2_text" || len(res.Delivered) != 0 {
		t.Fatalf("result %+v: %v", res, err)
	}
	var ev guesttools.DropEvent
	if err := json.Unmarshal(request("GET", "/v1/drop-events?wait=0", "", 200), &ev); err != nil ||
		ev.DropID != res.DropID || ev.Kind != "text" || ev.Text != value {
		t.Fatalf("event %+v: %v", ev, err)
	}
}

func (a *App) handleHostDrop(key, name string, req guesttools.HostDropRequest) (guesttools.HostDropResult, error) {
	reg := guestRegistration{captureGuestRoot(a), a.currentGuestToolsServer()}
	a.bindGuestCallbacks(reg.srv, reg.guestRoot)
	raw, _ := json.Marshal(req)
	r, _ := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/v1/host-drop", reg.srv.Port()), bytes.NewReader(raw))
	r.Header.Set("Authorization", "Bearer "+reg.srv.HostDropToken("", name))
	resp, err := http.DefaultClient.Do(r)
	var result guesttools.HostDropResult
	if err != nil {
		return result, err
	}
	defer resp.Body.Close()
	err = json.NewDecoder(resp.Body).Decode(&result)
	return result, err
}

func TestHostDropPublishCancelledOnRevocationOrRootSwitch(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		s := guesttools.NewTransportServer(nil)
		if _, err := s.Start(-1); err != nil {
			t.Fatal(err)
		}
		defer s.Close(context.Background())
		a := &App{cfg: &config.Config{DataRoot: t.TempDir()}, guestTools: s}
		c := guesttools.VMConfig{VMName: "mac", Token: "guest"}
		s.RegisterVM(c)
		share := a.vmSharedDir(c.VMName)
		path := filepath.Join(t.TempDir(), "drop.txt")
		if err := os.WriteFile(path, []byte("hello"), 0600); err != nil {
			t.Fatal(err)
		}
		// Stall between close of the temporary file and the final link.
		a.net.hostDropPublishMu.Lock()
		done := make(chan error, 1)
		go func() {
			_, err := a.handleHostDrop(vmKey(c.VMName), c.VMName, guesttools.HostDropRequest{Paths: []string{path}})
			done <- err
		}()
		deadline := time.Now().Add(3 * time.Second)
		for {
			if files, _ := filepath.Glob(filepath.Join(share, ".reims-deliver-*")); len(files) > 0 {
				break
			}
			if time.Now().After(deadline) {
				a.net.hostDropPublishMu.Unlock()
				t.Fatal("never reached staging")
			}
			time.Sleep(time.Millisecond)
		}
		if revoke {
			s.Revoke(c.VMName, 1)
		} else {
			a.mu.Lock()
			a.shell.dataRootGen += 2
			a.mu.Unlock()
		}
		a.net.hostDropPublishMu.Unlock()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("stale callback succeeded")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("callback blocked")
		}
		for {
			entries, _ := os.ReadDir(share)
			if len(entries) == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("temporary or published file survived", entries)
			}
			time.Sleep(time.Millisecond)
		}
	}
}

func TestHostDropWindowTextFallbackOnlyBeforeDelivery(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	offline := guesttools.ErrGuestToolsNotConnected
	if !windowTextFallback(ctx, "", offline) {
		t.Fatal("offline guest cannot use QMP")
	}
	for _, mode := range []string{"", "v2", "v3"} {
		for _, err := range []error{nil, context.Canceled, context.DeadlineExceeded, offline} {
			if mode == "" && err == offline {
				continue
			}
			if windowTextFallback(ctx, mode, err) {
				t.Fatalf("unsafe retry %s %v", mode, err)
			}
		}
	}
	cancel()
	if windowTextFallback(ctx, "", offline) {
		t.Fatal("cancelled request retried")
	}
}
