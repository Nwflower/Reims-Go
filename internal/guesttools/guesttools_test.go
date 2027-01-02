package guesttools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

type memClipboard struct {
	mu       sync.Mutex
	kind     ClipKind
	data     []byte
	files    []string
	seq      uint32
	readDone chan struct{}
}

func (m *memClipboard) SequenceNumber() uint32 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.seq
}

func (m *memClipboard) ReadText() (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.kind != ClipText && m.kind != "" {
		return "", nil
	}
	return string(m.data), nil
}

func (m *memClipboard) WriteText(s string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files = nil
	m.kind = ClipText
	m.data = []byte(s)
	m.seq++
	return nil
}

func (m *memClipboard) Read() (ClipPayload, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readDone != nil {
		close(m.readDone)
		m.readDone = nil
	}
	cp := make([]byte, len(m.data))
	copy(cp, m.data)
	k := m.kind
	if k == "" && len(cp) > 0 {
		k = ClipText
	}
	return ClipPayload{Kind: k, Data: cp, Files: append([]string(nil), m.files...)}, nil
}

func (m *memClipboard) WritePNG(b []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.files = nil
	m.kind = ClipPNG
	m.data = append([]byte(nil), b...)
	m.seq++
	return nil
}

func (m *memClipboard) WriteFiles(paths []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.kind = ClipFiles
	m.data = nil
	m.files = append([]string(nil), paths...)
	m.seq++
}

func makeSamplePNG(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 4, 3))
	for y := 0; y < 3; y++ {
		for x := 0; x < 4; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestDIBPNGRoundTrip(t *testing.T) {
	origPNG := makeSamplePNG(t, 0x12, 0x34, 0x56)
	dib, err := EncodePNGToDIB(origPNG)
	if err != nil {
		t.Fatalf("EncodePNGToDIB: %v", err)
	}
	roundPNG, err := DecodeDIBToPNG(dib)
	if err != nil {
		t.Fatalf("DecodeDIBToPNG: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(roundPNG))
	if err != nil {
		t.Fatalf("png.Decode: %v", err)
	}
	got := color.NRGBAModel.Convert(img.At(2, 1)).(color.NRGBA)
	if got.R != 0x12 || got.G != 0x34 || got.B != 0x56 || got.A != 255 {
		t.Fatalf("pixel = %+v, want {18 52 86 255}", got)
	}
}

func TestReadVMConfigStrictPreservesInvalidConfig(t *testing.T) {
	vmDir := t.TempDir()
	if _, configured, err := ReadVMConfigStrict(vmDir); configured || err != nil {
		t.Fatalf("missing config: configured=%v err=%v", configured, err)
	}
	path := filepath.Join(vmDir, ConfigFileName)
	for _, invalid := range []string{`{"token":`, `{"vm_name":"mac"}`} {
		if err := os.WriteFile(path, []byte(invalid), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, configured, err := ReadVMConfigStrict(vmDir); configured || err == nil {
			t.Fatalf("invalid config: configured=%v err=%v", configured, err)
		}
		if _, err := LoadOrCreateVMConfig(vmDir, "mac", "", 0); err == nil {
			t.Fatal("initialization succeeded with invalid config")
		}
		if contents, err := os.ReadFile(path); err != nil || string(contents) != invalid {
			t.Fatalf("invalid config was replaced: %q, %v", contents, err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, configured, err := ReadVMConfigStrict(vmDir); configured || err == nil {
		t.Fatalf("unreadable config: configured=%v err=%v", configured, err)
	}
	removed := filepath.Join(vmDir, "deleted")
	if err := SaveVMConfig(removed, VMConfig{}); !os.IsNotExist(err) {
		t.Fatalf("save into a deleted VM directory: %v", err)
	}
	if _, err := os.Stat(removed); !os.IsNotExist(err) {
		t.Fatalf("deleted VM directory reappeared: %v", err)
	}
}

func TestServerAuthClipboardAndSharedFiles(t *testing.T) {
	tmp := t.TempDir()
	vmDir := filepath.Join(tmp, "vm")
	if err := os.Mkdir(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sharedDir := filepath.Join(tmp, "shared")
	clip := &memClipboard{kind: ClipText, data: []byte("hello from windows")}

	srv := NewServer(clip)
	port, err := srv.Start(-1)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Close(context.Background())

	cfg, err := LoadOrCreateVMConfig(vmDir, "macos-tahoe", sharedDir, port)
	if err != nil {
		t.Fatalf("LoadOrCreateVMConfig: %v", err)
	}
	srv.RegisterVM(cfg)
	base := fmt.Sprintf("http://127.0.0.1:%d", port)

	// 1. Rejects missing or wrong Bearer token.
	resp, err := http.Get(base + "/v1/ping")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated ping: got %d, want 401", resp.StatusCode)
	}

	doReq := func(method, reqPath string, contentType string, body io.Reader) *http.Response {
		req, err := http.NewRequest(method, base+reqPath, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	// 2. Authenticated ping marks VM connected.
	r := doReq("GET", "/v1/ping", "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("ping status=%d", r.StatusCode)
	}
	if !srv.IsConnected("macos-tahoe", 5*time.Second) {
		t.Fatalf("expected VM to be marked connected after ping")
	}

	// 3. Clipboard text GET -> 200, then GET with since=<hash> -> 304, then POST updates host clipboard.
	r = doReq("GET", "/v1/clipboard", "", nil)
	b, _ := io.ReadAll(r.Body)
	h := r.Header.Get("X-Clip-Hash")
	r.Body.Close()
	if r.StatusCode != 200 || string(b) != "hello from windows" || h == "" {
		t.Fatalf("clipboard GET: status=%d body=%q hash=%q", r.StatusCode, string(b), h)
	}
	r = doReq("GET", "/v1/clipboard?since="+h, "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusNotModified {
		t.Fatalf("clipboard unchanged: status=%d, want 304", r.StatusCode)
	}
	r = doReq("POST", "/v1/clipboard", "text/plain; charset=utf-8", strings.NewReader("你好 macOS"))
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("clipboard POST: status=%d", r.StatusCode)
	}
	// Reject invalid non-UTF-8 (e.g. raw GBK bytes) instead of corrupting host clipboard.
	r = doReq("POST", "/v1/clipboard", "text/plain; charset=utf-8", bytes.NewReader([]byte{0xB6, 0xE0, 0xBA, 0xCB}))
	r.Body.Close()
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("non-UTF-8 clipboard POST: got %d, want 400", r.StatusCode)
	}
	if got, _ := clip.ReadText(); got != "你好 macOS" {
		t.Fatalf("host clipboard = %q, want %q", got, "你好 macOS")
	}

	// 4. Image (PNG) clipboard POST + GET with accept=image + long-poll immediate wake.
	samplePNG := makeSamplePNG(t, 200, 100, 50)
	r = doReq("POST", "/v1/clipboard", "image/png", bytes.NewReader(samplePNG))
	pngHash := r.Header.Get("X-Clip-Hash")
	r.Body.Close()
	if r.StatusCode != 200 || pngHash == "" {
		t.Fatalf("PNG clipboard POST: status=%d hash=%q", r.StatusCode, pngHash)
	}
	r = doReq("GET", "/v1/clipboard?accept=image", "", nil)
	gotPNG, _ := io.ReadAll(r.Body)
	gotKind := r.Header.Get("X-Clip-Kind")
	r.Body.Close()
	if r.StatusCode != 200 || gotKind != "png" || !bytes.Equal(gotPNG, samplePNG) {
		t.Fatalf("PNG clipboard GET: status=%d kind=%q len=%d", r.StatusCode, gotKind, len(gotPNG))
	}

	// Long-poll wakes up immediately when host clipboard changes.
	readDone := make(chan struct{})
	clip.mu.Lock()
	clip.readDone = readDone
	clip.mu.Unlock()
	doneCh := make(chan string, 1)
	go func() {
		lr := doReq("GET", "/v1/clipboard?since="+pngHash+"&wait=5&accept=image", "", nil)
		body, _ := io.ReadAll(lr.Body)
		lr.Body.Close()
		doneCh <- fmt.Sprintf("%d:%s", lr.StatusCode, string(body))
	}()
	select {
	case <-readDone:
	case <-time.After(2 * time.Second):
		t.Fatal("long-poll did not read the initial clipboard")
	}
	_ = clip.WriteText("woken immediately")
	srv.NotifyClipboardChanged()
	select {
	case got := <-doneCh:
		if got != "200:woken immediately" {
			t.Fatalf("long-poll result = %q, want 200:woken immediately", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("long-poll timed out instead of waking on change")
	}

	// 5. A version 22 agent can keep using prevent-sleep and WebDAV after a host upgrade.
	srv.SetPreventSleep("macos-tahoe", true)
	r = doReq("GET", "/v1/config", "", nil)
	var cfgResp struct {
		PreventSleep  bool   `json:"prevent_sleep"`
		WebDAVPath    string `json:"webdav_path"`
		KeymapEnabled bool   `json:"keymap_carrier_enabled"`
	}
	_ = json.NewDecoder(r.Body).Decode(&cfgResp)
	r.Body.Close()
	if !cfgResp.PreventSleep || cfgResp.WebDAVPath != "/dav/macos-tahoe/" || cfgResp.KeymapEnabled {
		t.Fatalf("unexpected /v1/config: %+v", cfgResp)
	}
	r = doReq("POST", "/v1/status", "application/json", strings.NewReader(`{"mount_mode":"webdav","sleep_active":true,"agent_version":22,"keymap_active":true}`))
	r.Body.Close()
	if r.StatusCode != 200 {
		t.Fatalf("/v1/status POST: status=%d", r.StatusCode)
	}
	st := srv.Status("macos-tahoe", 5*time.Second)
	if !st.Connected || st.MountMode != "webdav" || !st.SleepActive || st.AgentVersion != 22 {
		t.Fatalf("unexpected status: %+v", st)
	}

	// 6. Legacy shared files: reject path traversal, allow upload & download with UTF-8/spaces.
	r = doReq("GET", "/v1/file?path="+url.QueryEscape("../secret.txt"), "", nil)
	r.Body.Close()
	if r.StatusCode != http.StatusBadRequest {
		t.Fatalf("traversal must be 400, got %d", r.StatusCode)
	}
	r = doReq("PUT", "/v1/file?path="+url.QueryEscape("notes/测试 file.txt")+"&mtime=1700000100", "", bytes.NewBufferString("shared payload"))
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		t.Fatalf("file PUT status=%d", r.StatusCode)
	}
	r = doReq("GET", "/v1/files", "", nil)
	listBytes, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if !strings.Contains(string(listBytes), "1700000100\t14\tnotes/测试 file.txt") {
		t.Fatalf("unexpected /v1/files listing:\n%s", string(listBytes))
	}
	r = doReq("GET", "/v1/file?path="+url.QueryEscape("notes/测试 file.txt"), "", nil)
	dlBytes, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 200 || string(dlBytes) != "shared payload" {
		t.Fatalf("file GET: status=%d body=%q", r.StatusCode, string(dlBytes))
	}
}

func TestUnregisterVMReleasesVMState(t *testing.T) {
	srv := NewServer(&memClipboard{})
	cfg := VMConfig{
		VMName: "deleted-vm", Token: strings.Repeat("a", 64), SharedDir: t.TempDir(),
		DriveSharingEnabled: true, SharedDrives: []string{"C"}, DriveRoots: map[string]string{"C": t.TempDir()},
	}
	srv.RegisterVM(cfg)
	key := vmRegistryKey("", cfg.VMName)
	for _, drive := range []string{"", "C"} {
		if _, err := srv.getOrCreateDAVHandler(srv.vms[key].vmSnapshot, drive); err != nil {
			t.Fatal(err)
		}
	}

	srv.UnregisterVM(cfg.VMName)
	srv.mu.RLock()
	defer srv.mu.RUnlock()
	if len(srv.vms) != 0 || len(srv.davCache) != 0 {
		t.Fatalf("VM state remains: vms=%d davCache=%d", len(srv.vms), len(srv.davCache))
	}
}

func TestBuildToolsDiskImageAndScriptSyntax(t *testing.T) {
	tmp := t.TempDir()
	cfg := VMConfig{VMName: "macos-tahoe", Token: strings.Repeat("ab", 32), Port: 19847, PreventSleep: true, GuestTimezone: "Etc/GMT+8"}
	diskFiles := map[string][]byte{}
	for _, tf := range ToolsDiskFiles(cfg) {
		rc, err := tf.Open()
		if err != nil {
			t.Fatalf("open %s: %v", tf.Name, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read %s: %v", tf.Name, err)
		}
		if int64(len(data)) != tf.Size {
			t.Fatalf("%s size mismatch: got %d, declared %d", tf.Name, len(data), tf.Size)
		}
		diskFiles[tf.Name] = data
	}
	for _, file := range []struct{ name, content string }{
		{"config", "REIMS_VM='macos-tahoe'\n"},
		{"guest-tools.sh", fmt.Sprintf(`\"agent_version\":%d,`, CurrentAgentVersion)},
		{"Install-Reims-Tools.command", "Apply-Timezone.command"},
		{"Uninstall-Reims-Tools.command", guestTimezoneSudoers},
		{"Apply-Prevent-Sleep-pmset.command", ""},
		{"set-timezone.sh", guestTimezoneHelper},
		{"Apply-Timezone.command", guestApplyTimezone},
	} {
		data, ok := diskFiles[file.name]
		if !ok || len(data) == 0 {
			t.Fatalf("missing %s in REIMSTOOLS files", file.name)
		}
		if !strings.Contains(string(data), file.content) {
			t.Errorf("unexpected %s contents", file.name)
		}
		if file.name == "config" && strings.Contains(string(data), "REIMS_TIMEZONE=") {
			t.Error("tools image config contains a build-time timezone")
		}
	}
	for name, script := range map[string][]byte{
		"dns-proxy.pl":              guestDNSProxy,
		"Apply-Host-DNS.command":    guestApplyHostDNS,
		"Disable-Host-DNS.command":  guestDisableHostDNS,
		"active-window-reporter.js": guestWindowReporter,
	} {
		got, ok := diskFiles[name]
		if !ok {
			t.Fatalf("missing %s in REIMSTOOLS files", name)
		}
		if !bytes.Equal(got, bytes.ReplaceAll(script, []byte("\r\n"), []byte("\n"))) {
			t.Fatalf("unexpected content in %s on REIMSTOOLS", name)
		}
	}

	// Syntax check every generated POSIX script if sh is available.
	shBin, err := exec.LookPath("sh")
	if runtime.GOOS == "windows" {
		const gitSH = "C:/Program Files/Git/bin/sh.exe"
		if _, statErr := os.Stat(gitSH); statErr == nil {
			shBin, err = gitSH, nil
		}
	}
	if err != nil {
		const msysSH = `D:\DevTools\msys64\usr\bin\sh.exe`
		if _, statErr := os.Stat(msysSH); statErr == nil {
			shBin = msysSH
		}
	}
	if shBin == "" {
		return
	}
	lockShellFixture(t)
	_, rootScript, _ := strings.Cut(guestApplyTimezone, "<<'ROOT'\n")
	rootScript, _, _ = strings.Cut(rootScript, "\nROOT\n")
	for name, content := range map[string][]byte{
		"guest-tools.sh":                    GuestAgentScript(),
		"Install-Reims-Tools.command":       GuestInstallScript(),
		"Uninstall-Reims-Tools.command":     GuestUninstallScript(),
		"Apply-Prevent-Sleep-pmset.command": GuestPmsetScript(),
		"Apply-Host-DNS.command":            guestApplyHostDNS,
		"Disable-Host-DNS.command":          guestDisableHostDNS,
		"set-timezone.sh":                   []byte(guestTimezoneHelper),
		"Apply-Timezone.command":            []byte(guestApplyTimezone),
		"apply-timezone-root.sh":            []byte(rootScript),
	} {
		p := filepath.Join(tmp, name)
		if err := os.WriteFile(p, content, 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(shBin, "-n", p).CombinedOutput(); err != nil {
			t.Fatalf("sh -n %s failed: %v\n%s", name, err, out)
		}
	}
	// Send the cases through stdin. The Windows sh launcher can split a
	// newline inside an argument, turning one invalid zone into two valid ones.
	var validation strings.Builder
	validation.WriteString(guestTimezoneValidation)
	validation.WriteString(`
check_timezone() {
    if valid_timezone "$1"; then got=true; else got=false; fi
    if [ "$got" != "$2" ]; then
        printf 'timezone <%s>: got %s, want %s\n' "$1" "$got" "$2" >&2
        exit 1
    fi
}
`)
	for _, tc := range []struct {
		tz    string
		valid bool
	}{
		{"UTC", true}, {"Asia/Shanghai", true}, {"America/Argentina/Buenos_Aires", true}, {"Etc/GMT+8", true},
		{"", false}, {"../UTC", false}, {"-UTC", false}, {"/UTC", false}, {"UTC/", false}, {"a/b/c/d", false},
		{"America/New York", false}, {"UTC\nUTC", false}, {"UTC;date", false}, {strings.Repeat("A", 65), false},
	} {
		fmt.Fprintf(&validation, "check_timezone %s %t\n", shellSingleQuote(tc.tz), tc.valid)
	}
	validate := exec.Command(shBin, "-s")
	validate.Stdin = strings.NewReader(validation.String())
	if out, err := validate.CombinedOutput(); err != nil {
		t.Errorf("shell timezone validation: %v: %s", err, out)
	}
	for _, tc := range []struct {
		config, want string
		present      bool
	}{
		{`{"timezone":"America/Argentina/Buenos_Aires","vm":"mac"}`, "America/Argentina/Buenos_Aires", true},
		{`{"timezone":"","vm":"mac"}`, "", true},
		{`{"vm":"\"timezone\":\"UTC\""}`, "", false},
	} {
		cmd := exec.Command(shBin, "-s")
		cmd.Stdin = strings.NewReader(guestTimezoneConfig + "config_timezone \"$REIMS_TEST_CONFIG\"\n")
		cmd.Env = append(os.Environ(), "REIMS_TEST_CONFIG="+tc.config)
		if out, err := cmd.CombinedOutput(); (err == nil) != tc.present || strings.TrimSpace(string(out)) != tc.want {
			t.Errorf("shell timezone from %s = %q, %v, want %q", tc.config, out, err, tc.want)
		}
	}
	testTimezoneScripts(t, shBin, rootScript)
}

func waitForGuestCondition(t *testing.T, description string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !ready() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", description)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestTextInputV3HandshakeAndV2Fallback(t *testing.T) {
	tmp := t.TempDir()
	srv := NewServer(&memClipboard{kind: ClipText, data: []byte("host-clip")})
	port, err := srv.Start(-1)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close(context.Background())

	vmDir := filepath.Join(tmp, "vm")
	if err := os.Mkdir(vmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadOrCreateVMConfig(vmDir, "mac", filepath.Join(tmp, "share"), port)
	if err != nil {
		t.Fatal(err)
	}
	srv.RegisterVM(cfg)
	base := fmt.Sprintf("http://127.0.0.1:%d", port)

	// Disconnected VM returns ErrGuestToolsNotConnected.
	if _, err := srv.InjectText(context.Background(), "mac", "你好", nil); err != ErrGuestToolsNotConnected {
		t.Fatalf("disconnected InjectText err = %v, want ErrGuestToolsNotConnected", err)
	}

	// Simulate Guest Tools v2 (only polls /v1/clipboard, never /v1/text-input).
	v2Done := make(chan string, 1)
	go func() {
		req, _ := http.NewRequest("GET", base+"/v1/clipboard?since="+textHash("host-clip")+"&wait=5", nil)
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		v2Done <- string(b)
	}()
	waitForGuestCondition(t, "v2 long-poll authentication", func() bool {
		return srv.IsConnected("mac", 5*time.Second)
	})
	pastedV2 := false
	mode, err := srv.InjectText(context.Background(), "mac", "远程中文v2", func(context.Context) error {
		pastedV2 = true
		return nil
	})
	if err != nil || mode != "v2" || !pastedV2 {
		t.Fatalf("v2 fallback: mode=%q pasted=%v err=%v", mode, pastedV2, err)
	}
	if got := <-v2Done; got != "远程中文v2" {
		t.Fatalf("v2 guest received %q, want 远程中文v2", got)
	}

	// Simulate Guest Tools v3 worker on /v1/text-input + /v1/text-input/ack.
	var order []string
	var orderMu sync.Mutex
	record := func(step string) {
		orderMu.Lock()
		order = append(order, step)
		orderMu.Unlock()
	}
	v3Err := make(chan error, 1)
	go func() {
		req, _ := http.NewRequest("GET", base+"/v1/text-input?wait=5", nil)
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			v3Err <- err
			return
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		id := resp.Header.Get("X-Input-Id")
		if string(body) != "你好世界🎉" || id == "" {
			v3Err <- fmt.Errorf("unexpected v3 payload=%q id=%q", string(body), id)
			return
		}
		record("guest-pbcopy")
		ackReq, _ := http.NewRequest("POST", base+"/v1/text-input/ack?id="+id, nil)
		ackReq.Header.Set("Authorization", "Bearer "+cfg.Token)
		ackResp, err := http.DefaultClient.Do(ackReq)
		if err != nil {
			v3Err <- err
			return
		}
		ackResp.Body.Close()
		record("guest-restore")
		v3Err <- nil
	}()
	waitForGuestCondition(t, "v3 text-input poll", func() bool {
		srv.mu.RLock()
		defer srv.mu.RUnlock()
		return srv.vms[normalizeVMRegistryKey("mac")].texts.waiters > 0
	})
	mode, err = srv.InjectText(context.Background(), "mac", "你好世界🎉", func(context.Context) error {
		record("host-cmd-v")
		return nil
	})
	if err != nil || mode != "v3" {
		t.Fatalf("v3 InjectText: mode=%q err=%v", mode, err)
	}
	if err := <-v3Err; err != nil {
		t.Fatalf("v3 guest worker: %v", err)
	}
	wantOrder := "guest-pbcopy,host-cmd-v,guest-restore"
	if got := strings.Join(order, ","); got != wantOrder {
		t.Fatalf("handshake order = %s, want %s", got, wantOrder)
	}

	// Test POST /v1/host-text callback.
	hostTextCh := make(chan string, 1)
	srv.SetHostTextHandler(func(_ context.Context, _, vmName, text string) {
		hostTextCh <- vmName + ":" + text
	})
	req, _ := http.NewRequest("POST", base+"/v1/host-text", strings.NewReader("语音输入测试"))
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusAccepted {
		t.Fatalf("host-text: status=%v err=%v", resp, err)
	}
	resp.Body.Close()
	select {
	case got := <-hostTextCh:
		if got != "mac:语音输入测试" {
			t.Fatalf("host-text callback got %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("host-text callback not called")
	}
}
