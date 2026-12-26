package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

func TestProtectedPhaseConfirmationLifecycle(t *testing.T) {
	ct := newConsoleTestApp(t)
	a := ct.app
	const pid = "reims.autoinstall"
	a.grantEphemeralVMAccess(pid, ct.ref.Key())

	if err := os.WriteFile(filepath.Join(ct.vmRoot, "dev", "phase"), []byte(driver.PhaseInstaller), 0o644); err != nil {
		t.Fatal(err)
	}

	prompts := make(chan ConfirmPrompt, 4)
	a.confirm.emit = func(p ConfirmPrompt) { prompts <- p }

	// First screenshot during installer phase triggers async confirmation and returns confirmation_required.
	_, _, err := a.resolveComputerUseVM(context.Background(), nil, pid, ct.ref.Key(), false)
	if err == nil || !strings.Contains(err.Error(), "confirmation_required") {
		t.Fatalf("first installer call err = %v, want confirmation_required", err)
	}
	var p ConfirmPrompt
	select {
	case p = <-prompts:
	case <-time.After(2 * time.Second):
		t.Fatal("expected confirmation prompt to be emitted")
	}
	if p.Kind != "protected_phase" || p.Phase != driver.PhaseInstaller || !p.AllowDurationChoice {
		t.Fatalf("unexpected prompt: %+v", p)
	}

	// Approving with until_phase_exit unlocks both screenshot and write calls.
	if err := a.ResolveConfirmRequest(p.ID, true, 30, true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "protected phase grant active", func() bool {
		_, _, err := a.resolveComputerUseVM(context.Background(), nil, pid, ct.ref.Key(), false)
		return err == nil
	})

	// Leaving installer -> normal revokes the until_phase_exit grant cleanly.
	a.trackVMPhaseTransitions([]driver.VMListItem{{DriverID: ct.ref.DriverID, Name: "dev", State: "running", Phase: driver.PhaseInstaller}})
	a.trackVMPhaseTransitions([]driver.VMListItem{{DriverID: ct.ref.DriverID, Name: "dev", State: "running", Phase: driver.PhaseNormal}})

	// Re-entering recovery must ask for confirmation again.
	if err := os.WriteFile(filepath.Join(ct.vmRoot, "dev", "phase"), []byte(driver.PhaseRecovery), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err = a.resolveComputerUseVM(context.Background(), nil, pid, ct.ref.Key(), false)
	if err == nil || !strings.Contains(err.Error(), "confirmation_required") {
		t.Fatalf("after leaving phase, recovery err = %v, want confirmation_required", err)
	}
	p2 := <-prompts
	if err := a.ResolveConfirmRequest(p2.ID, false, 0, false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "denial recorded", func() bool {
		_, _, err := a.resolveComputerUseVM(context.Background(), nil, pid, ct.ref.Key(), false)
		return err != nil && strings.Contains(err.Error(), "confirmation_denied")
	})
}

func TestPhysicalTakeoverDefaultAutoResumes(t *testing.T) {
	ct := newConsoleTestApp(t)
	a, key := ct.app, ct.ref.Key()
	a.cfg.AgentTakeoverPauseSec = nil
	a.grantEphemeralVMAccess("reims.autoinstall", key)
	if _, _, err := a.resolveComputerUseVM(context.Background(), nil, "reims.autoinstall", key, true); err != nil {
		t.Fatal(err)
	}
	a.sessions.mu.Lock()
	sess := a.sessions.active[key]
	sess.takeoverPolicy = "manual"
	a.sessions.mu.Unlock()
	start := time.Now()
	a.handlePhysicalUserTakeover(key, "mouse_move")
	a.sessions.mu.Lock()
	until := sess.takeoverUntil
	sess.takeoverUntil = time.Now().Add(-time.Second)
	a.sessions.mu.Unlock()
	if until.Before(start.Add(3*time.Second)) || until.After(time.Now().Add(3*time.Second)) {
		t.Fatalf("default takeover deadline = %v, want 3s after input", until)
	}
	if err := a.checkUserTakeover(key, "dev"); err != nil {
		t.Fatalf("expired physical takeover should auto-resume: %v", err)
	}
	if err := a.PauseAgentSession(ct.ref.DriverID, "dev"); err != nil {
		t.Fatal(err)
	}
	a.handlePhysicalUserTakeover(key, "mouse_move")
	a.sessions.mu.Lock()
	sess.takeoverUntil = time.Now().Add(-time.Second)
	a.sessions.mu.Unlock()
	if err := a.checkUserTakeover(key, "dev"); err == nil || !strings.Contains(err.Error(), "session_paused") {
		t.Fatalf("explicit pause must outlast physical takeover: %v", err)
	}
}

func TestAgentSessionTakeoverAndStop(t *testing.T) {
	ct := newConsoleTestApp(t)
	a := ct.app
	const pid = "reims.autoinstall"
	a.grantEphemeralVMAccess(pid, ct.ref.Key())

	// Implicit session opens on first write call even without session.begin.
	_, _, err := a.resolveComputerUseVM(context.Background(), nil, pid, ct.ref.Key(), true)
	if err != nil {
		t.Fatalf("write call in normal phase failed: %v", err)
	}
	sessions := a.activeAgentSessions()
	if len(sessions) != 1 || sessions[0].VMKey != ct.ref.Key() {
		t.Fatalf("expected implicit session, got %+v", sessions)
	}

	// Physical takeover pauses writes immediately with user_takeover.
	zero := 0 // manual resume mode
	a.cfg.AgentTakeoverPauseSec = &zero
	a.handlePhysicalUserTakeover(ct.ref.Key(), "mouse_move")
	if _, _, err := a.resolveComputerUseVM(context.Background(), nil, pid, ct.ref.Key(), true); err == nil || !strings.Contains(err.Error(), "user_takeover") {
		t.Fatalf("write during takeover err = %v, want user_takeover", err)
	}

	// Manual resume restores writes.
	if err := a.ResumeAgentSession(ct.ref.DriverID, "dev"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.resolveComputerUseVM(context.Background(), nil, pid, ct.ref.Key(), true); err != nil {
		t.Fatalf("write after resume failed: %v", err)
	}

	// StopAgentSession cancels in-flight context, clears session, and revokes phase auth within 1s.
	a.grantProtectedPhase(pid, ct.ref.Key(), driver.PhaseInstaller, 30, true)
	callCtx, cancel := a.withSessionContext(context.Background(), ct.ref.Key())
	defer cancel()
	start := time.Now()
	if err := a.StopAgentSession(ct.ref.DriverID, "dev"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-callCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("in-flight session context was not canceled within 1s")
	}
	if time.Since(start) > time.Second {
		t.Fatalf("StopAgentSession took %v, want < 1s", time.Since(start))
	}
	if len(a.activeAgentSessions()) != 0 {
		t.Fatalf("session still active after Stop")
	}
	if _, ok := a.lookupProtectedPhaseGrant(pid, ct.ref.Key()); ok {
		t.Fatal("protected phase grant was not revoked on Stop")
	}
}

func TestScreenshotRegionPNGAndTelemetryRedaction(t *testing.T) {
	ct := newConsoleTestApp(t)
	a := ct.app
	const pid = "reims.autoinstall"
	a.grantEphemeralVMAccess(pid, ct.ref.Key())

	// Request cropped lossless PNG region from the driver console frame (40x30 in stub).
	rawReq, _ := json.Marshal(map[string]any{
		"vm":     ct.ref.Key(),
		"format": "png",
		"region": map[string]int{"x": 4, "y": 4, "width": 20, "height": 12},
	})
	res, err := a.handleComputerUseScreenshot(context.Background(), rawReq, nil, pid)
	if err != nil {
		t.Fatalf("handleComputerUseScreenshot region png: %v", err)
	}
	m := res.(pluginproto.ScreenshotResult)
	if m.MIMEType != "image/png" || m.Width != 20 || m.Height != 12 {
		t.Fatalf("unexpected screenshot result: %v x %v (%v)", m.Width, m.Height, m.MIMEType)
	}
	rawPNG, err := base64.StdEncoding.DecodeString(m.Data)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := png.Decode(bytes.NewReader(rawPNG))
	if err != nil || decoded.Bounds().Dx() != 20 || decoded.Bounds().Dy() != 12 {
		t.Fatalf("decoded png mismatch: err=%v", err)
	}

	// Telemetry redacts sensitive serial/UUID/MAC values from QEMU errors.
	a.recordTelemetryMilestone(ct.ref.Key(), "serial:xnu")
	a.recordTelemetryColdReboot(ct.ref.Key())
	a.recordTelemetryQemuError(ct.ref.Key(), "ERROR serial=C02XYZ123456 mac=52:54:00:aa:bb:cc uuid=12345678-1234-1234-1234-1234567890ab")
	telReq, _ := json.Marshal(map[string]any{"vm": ct.ref.Key()})
	telRes, err := a.handleComputerUseVMTelemetry(context.Background(), telReq, nil, pid)
	if err != nil {
		t.Fatalf("handleComputerUseVMTelemetry: %v", err)
	}
	tm := telRes.(map[string]any)
	if tm["cold_reboot_count"] != 1 {
		t.Fatalf("cold_reboot_count = %v, want 1", tm["cold_reboot_count"])
	}
	errs := tm["qemu_errors"].([]string)
	if len(errs) != 1 || strings.Contains(errs[0], "52:54:00:aa:bb:cc") || strings.Contains(errs[0], "12345678-1234-1234-1234-1234567890ab") {
		t.Fatalf("telemetry qemu_errors not redacted: %+v", errs)
	}
}

func TestTypeSecretPermissionPolicy(t *testing.T) {
	a := &App{cfg: &config.Config{DataRoot: t.TempDir()}}
	mgr, err := plugin.NewManager(plugin.ManagerOptions{
		DataRoot:    a.cfg.DataRoot,
		HostVersion: "0.3.0",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	register := func(id string, trust plugin.TrustLevel, perms, approved []string) {
		if err := mgr.Registry().Register(plugin.PluginDef{
			Manifest:            plugin.Manifest{Schema: 1, ID: id, Version: "1.0.0", Name: plugin.LocalizedText{EnUS: id}, Permissions: perms},
			Source:              plugin.SourceLocal,
			Trust:               trust,
			Desired:             true,
			ApprovedPermissions: approved,
		}); err != nil {
			t.Fatal(err)
		}
	}
	register("reims.autoinstall", plugin.TrustOfficial, []string{"qmp:write"}, []string{"qmp:write"})
	register("community.authorized", plugin.TrustCommunity, []string{"qmp:write"}, []string{"qmp:write"})
	register("community.unapproved", plugin.TrustCommunity, []string{"qmp:write"}, nil)
	register("community.readonly", plugin.TrustCommunity, []string{"vm:read"}, nil)
	mgr.Registry().Reconcile(context.Background())

	if err := authorizeHostMethod(mgr, "reims.autoinstall", "host/console.typeSecret"); err != nil {
		t.Fatalf("official plugin with approved qmp:write should be authorized for typeSecret: %v", err)
	}
	if err := authorizeHostMethod(mgr, "community.authorized", "host/console.typeSecret"); err != nil {
		t.Fatalf("community plugin with approved qmp:write should be authorized for typeSecret: %v", err)
	}
	if err := authorizeHostMethod(mgr, "community.unapproved", "host/console.typeSecret"); err == nil {
		t.Fatal("plugin with unapproved qmp:write must be rejected from typeSecret")
	}
	if err := authorizeHostMethod(mgr, "community.readonly", "host/console.typeSecret"); err == nil {
		t.Fatal("plugin without qmp:write must be rejected from typeSecret")
	}
}

func TestDownloadCustomMirrorRequiresConfirmationAndSHA256(t *testing.T) {
	body := []byte("rapidocr-bundle-bytes")
	sum := sha256.Sum256(body)
	sumHex := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	e := newDownloadTestEnv(t, "https://allowed.example.com")
	e.app.confirm.emit = func(p ConfirmPrompt) {
		if p.Kind != "custom_mirror" {
			t.Errorf("expected custom_mirror prompt, got %+v", p)
		}
		go func() { _ = e.app.ResolveConfirmRequest(p.ID, true, 0, false) }()
	}

	// Unregistered plugin must NEVER bypass AuthorizeNetOrigin via allow_custom_mirror.
	if _, err := e.start(t, "unknown.plugin", map[string]any{
		"url":                 srv.URL + "/bundle.zip",
		"sha256":              sumHex,
		"dest":                "ocr/bundle.zip",
		"allow_custom_mirror": true,
	}); err == nil || !strings.Contains(err.Error(), "unknown plugin") {
		t.Fatalf("unknown plugin custom mirror err = %v, want unknown plugin error", err)
	}

	// Custom mirror URL with userinfo must be rejected even with pinned sha256.
	if _, err := e.start(t, e.plugin, map[string]any{
		"url":                 "https://user:pass@mirror.example.com/bundle.zip",
		"sha256":              sumHex,
		"dest":                "ocr/bundle.zip",
		"allow_custom_mirror": true,
	}); err == nil || !strings.Contains(err.Error(), "user info") {
		t.Fatalf("custom mirror with userinfo err = %v, want user info error", err)
	}

	// Custom mirror without sha256 must be rejected.
	if _, err := e.start(t, e.plugin, map[string]any{
		"url":                 srv.URL + "/bundle.zip",
		"dest":                "ocr/bundle.zip",
		"allow_custom_mirror": true,
	}); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("custom mirror without sha256 err = %v, want sha256 error", err)
	}

	// Custom mirror with pinned sha256 + user confirmation succeeds.
	id, err := e.start(t, e.plugin, map[string]any{
		"url":                 srv.URL + "/bundle.zip",
		"sha256":              sumHex,
		"dest":                "ocr/bundle.zip",
		"connect_timeout_ms":  5000,
		"stall_timeout_ms":    15000,
		"allow_custom_mirror": true,
	})
	if err != nil {
		t.Fatalf("custom mirror download failed: %v", err)
	}
	ev := e.final(t, id)
	if ev.Status != "done" {
		t.Fatalf("download status = %+v, want done", ev)
	}
}
