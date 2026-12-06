package autoinstall

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/ocr"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/runner"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

type stubOCREngine struct {
	closed atomic.Bool
}

func (e *stubOCREngine) Name() string      { return "stub" }
func (e *stubOCREngine) MaxDimension() int { return 2600 }
func (e *stubOCREngine) Recognize(_ context.Context, _ image.Image) (ocr.Result, error) {
	return ocr.Result{Backend: "stub"}, nil
}
func (e *stubOCREngine) Close() error {
	e.closed.Store(true)
	return nil
}

func blankPNGBase64() string {
	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 16, 16)))
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestServicePreflightUsesSavedOCRSetting(t *testing.T) {
	var seenBackend string
	svc := NewService(ServiceOptions{
		DataDir: t.TempDir(),
		GetSetting: func(_, key string) (any, bool) {
			if key == "ocr_backend" {
				return "rapidocr", true
			}
			return nil, false
		},
		ProbeOCR: func(guestLang, _ string, preferredBackend string) ocr.ProbeReport {
			seenBackend = preferredBackend
			return ocr.ProbeReport{
				GuestLang:         guestLang,
				RequiredLanguage:  "zh-hans",
				RapidOCRInstalled: true,
				ActiveBackend:     "rapidocr",
			}
		},
	})

	var resp map[string]any
	if err := svc.Call(context.Background(), "autoinstall/preflight", map[string]any{
		"vm":         "builtin.driver.reims-macos::demo",
		"guest_lang": "zh-Hans:0",
	}, &resp); err != nil {
		t.Fatalf("preflight call failed: %v", err)
	}
	if seenBackend != "rapidocr" {
		t.Fatalf("expected saved ocr_backend=rapidocr, got %q", seenBackend)
	}
	if ready, _ := resp["ready"].(bool); !ready {
		t.Fatalf("expected ready=true, got %+v", resp)
	}
}

func TestServiceStartPauseResumeStopAndStopAll(t *testing.T) {
	blankB64 := blankPNGBase64()
	var (
		mu       sync.Mutex
		sessions = map[string]int{}
		ended    = map[string]int{}
	)
	eng := &stubOCREngine{}

	svc := NewService(ServiceOptions{
		DataDir: t.TempDir(),
		CallHost: func(_ context.Context, method string, params any, out any) error {
			switch method {
			case "host/session.begin":
				var req pluginsdk.SessionBeginRequest
				b, _ := json.Marshal(params)
				_ = json.Unmarshal(b, &req)
				mu.Lock()
				sessions[req.VM]++
				mu.Unlock()
				return nil
			case "host/session.end":
				var req struct {
					VM string `json:"vm"`
				}
				b, _ := json.Marshal(params)
				_ = json.Unmarshal(b, &req)
				mu.Lock()
				ended[req.VM]++
				mu.Unlock()
				return nil
			case "host/session.update", "host/notify":
				return nil
			case "host/vm.telemetry":
				if out != nil {
					b, _ := json.Marshal(pluginsdk.VMTelemetry{State: "running", Phase: "installer"})
					return json.Unmarshal(b, out)
				}
				return nil
			case "host/console.screenshot":
				if out != nil {
					b, _ := json.Marshal(pluginsdk.ScreenshotResult{
						Width: 16, Height: 16, SourceWidth: 16, SourceHeight: 16, Blank: true, Data: blankB64,
					})
					return json.Unmarshal(b, out)
				}
				return nil
			default:
				return nil
			}
		},
		OpenOCR: func(_, _, _ string) (ocr.Engine, ocr.ProbeReport, error) {
			return eng, ocr.ProbeReport{ActiveBackend: "stub"}, nil
		},
		RunnerOptions: runner.Options{
			PollInterval:   15 * time.Millisecond,
			Stage3Interval: 15 * time.Millisecond,
			PostActionWait: 15 * time.Millisecond,
		},
	})

	const vmKey = "builtin.driver.reims-macos::svc-test"
	var st runner.RunStatusView
	if err := svc.Call(context.Background(), "autoinstall/start", runner.RunConfig{
		VM:          vmKey,
		Mode:        runner.ModeRecoveryOnly,
		GuestLang:   "zh-Hans:0",
		SLAAccepted: true,
	}, &st); err != nil {
		t.Fatalf("autoinstall/start failed: %v", err)
	}
	if st.Status != runner.StatusRunning {
		t.Fatalf("expected running status, got %+v", st)
	}

	// Pause via host notification, verify status, then resume.
	svc.Notify("session/paused", map[string]any{"vm": vmKey, "reason": "user_paused"})
	if err := svc.Call(context.Background(), "autoinstall/status", map[string]any{"vm": vmKey}, &st); err != nil {
		t.Fatalf("status after pause: %v", err)
	}
	if st.Status != runner.StatusPausedForUser {
		t.Fatalf("expected paused_for_user, got %+v", st)
	}

	svc.Notify("session/resumed", map[string]any{"vm": vmKey})
	if err := svc.Call(context.Background(), "autoinstall/status", map[string]any{"vm": vmKey}, &st); err != nil {
		t.Fatalf("status after resume: %v", err)
	}
	if st.Status != runner.StatusRunning {
		t.Fatalf("expected running after resume, got %+v", st)
	}

	// Diagnostic summary works while running.
	var diag map[string]any
	if err := svc.Call(context.Background(), "autoinstall/diagnosticSummary", map[string]any{"vm": vmKey}, &diag); err != nil {
		t.Fatalf("diagnosticSummary: %v", err)
	}
	if diag["vm"] != vmKey {
		t.Fatalf("unexpected diagnostic summary: %+v", diag)
	}

	// StopAll cleanly stops active runners, ends sessions, and closes OCR engine.
	svc.StopAll()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !eng.closed.Load() {
		time.Sleep(5 * time.Millisecond)
	}
	if !eng.closed.Load() {
		t.Fatal("expected OCR engine to be closed after StopAll")
	}
	mu.Lock()
	beganCount := sessions[vmKey]
	endedCount := ended[vmKey]
	mu.Unlock()
	if beganCount != 1 || endedCount != 1 {
		t.Fatalf("expected begin=1 end=1, got begin=%d end=%d", beganCount, endedCount)
	}
}

func TestServiceDownloadOCREarlyProgressNotificationDoesNotHang(t *testing.T) {
	payload := []byte("rapidocr-test-model-bytes")
	sum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(sum[:])

	var svc *Service
	svc = NewService(ServiceOptions{
		DataDir: t.TempDir(),
		CallHost: func(_ context.Context, method string, params any, out any) error {
			switch method {
			case "host/ui.confirm":
				b, _ := json.Marshal(pluginsdk.ConfirmResult{Approved: true})
				return json.Unmarshal(b, out)
			case "host/download.start":
				var req pluginsdk.DownloadRequest
				b, _ := json.Marshal(params)
				_ = json.Unmarshal(b, &req)
				if err := os.WriteFile(req.Dest, payload, 0o644); err != nil {
					return err
				}
				// Deliver terminal notification BEFORE returning download ID to test race safety!
				svc.Notify("download/progress", pluginsdk.DownloadEvent{
					ID:     "dl-early-1",
					Status: "done",
					Path:   req.Dest,
				})
				bOut, _ := json.Marshal(map[string]any{"id": "dl-early-1"})
				return json.Unmarshal(bOut, out)
			default:
				return nil
			}
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var resp map[string]any
	err := svc.Call(ctx, "autoinstall/downloadOCR", map[string]any{
		"assets": []ocr.AssetSpec{{
			Name:    "test.onnx",
			SHA256:  wantHex,
			Mirrors: []string{"https://modelscope.cn/test.onnx"},
		}},
	}, &resp)
	if err != nil {
		t.Fatalf("downloadOCR with early progress failed: %v", err)
	}
	if ok, _ := resp["ok"].(bool); !ok {
		t.Fatalf("expected ok=true, got %+v", resp)
	}
}

func TestServiceSessionStoppedPermissionDeniedPreservesFallbackOutcome(t *testing.T) {
	const vmKey = "builtin.driver.reims-macos::deny-outcome"
	const fallbackMsg = "已拒绝插件运行权限，已为你切回原版手动安装引导"
	dataDir := t.TempDir()
	eng := &stubOCREngine{}

	beginCalled := make(chan struct{})
	releaseBegin := make(chan struct{})

	svc := NewService(ServiceOptions{
		DataDir: dataDir,
		CallHost: func(_ context.Context, method string, _ any, _ any) error {
			switch method {
			case "host/session.begin":
				close(beginCalled)
				<-releaseBegin
				return errors.New("confirmation_denied: user denied")
			default:
				return nil
			}
		},
		OpenOCR: func(_, _, _ string) (ocr.Engine, ocr.ProbeReport, error) {
			return eng, ocr.ProbeReport{ActiveBackend: "stub"}, nil
		},
		RunnerOptions: runner.Options{
			DisableSleep: true,
		},
	})

	var st runner.RunStatusView
	if err := svc.Call(context.Background(), "autoinstall/start", runner.RunConfig{
		VM:          vmKey,
		Mode:        runner.ModeRecoveryOnly,
		GuestLang:   "zh-Hans:0",
		SLAAccepted: true,
	}, &st); err != nil {
		t.Fatalf("autoinstall/start failed: %v", err)
	}

	select {
	case <-beginCalled:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for host/session.begin")
	}

	// Host denies permission and delivers session/stopped BEFORE BeginSession returns.
	svc.Notify("session/stopped", map[string]any{
		"vm":      vmKey,
		"reason":  "confirmation_denied",
		"message": fallbackMsg,
	})
	close(releaseBegin)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !eng.closed.Load() {
		time.Sleep(5 * time.Millisecond)
	}
	if !eng.closed.Load() {
		t.Fatal("expected OCR engine to close after permission-denied stop")
	}

	var finalStatus runner.RunStatusView
	if err := svc.Call(context.Background(), "autoinstall/status", map[string]any{"vm": vmKey}, &finalStatus); err != nil {
		t.Fatalf("autoinstall/status failed: %v", err)
	}
	if finalStatus.Status != runner.StatusFailed || finalStatus.PauseReason != "confirmation_denied" || finalStatus.Message != fallbackMsg {
		t.Fatalf("unexpected final status after permission denial: %+v", finalStatus)
	}
	cp, ok := runner.LoadCheckpoint(dataDir, vmKey)
	if !ok || cp.Status != runner.StatusFailed || cp.PauseReason != "confirmation_denied" || cp.Message != fallbackMsg {
		t.Fatalf("unexpected on-disk checkpoint after permission denial: ok=%v cp=%+v", ok, cp)
	}
}

func TestServiceResumeRejectsCompletedAndDownloadValidatesBeforeConfirm(t *testing.T) {
	dataDir := t.TempDir()
	const vmKey = "builtin.driver.reims-macos::done-vm"
	confirmCalled := false
	svc := NewService(ServiceOptions{
		DataDir: dataDir,
		CallHost: func(_ context.Context, method string, _ any, _ any) error {
			if method == "host/ui.confirm" {
				confirmCalled = true
			}
			return nil
		},
		OpenOCR: func(_, _, _ string) (ocr.Engine, ocr.ProbeReport, error) {
			return &stubOCREngine{}, ocr.ProbeReport{ActiveBackend: "stub"}, nil
		},
	})

	// Completed checkpoint on disk must not be restarted by autoinstall/resume.
	if err := os.MkdirAll(dataDir+"/runs", 0o755); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(runner.Checkpoint{
		Version: 1,
		VM:      vmKey,
		Stage:   runner.StageDesktopReady,
		Status:  runner.StatusCompleted,
		Config:  runner.RunConfig{VM: vmKey, Mode: runner.ModeRecoveryOnly, GuestLang: "zh-Hans:0", SLAAccepted: true},
	})
	if err := os.WriteFile(dataDir+"/runs/builtin.driver.reims-macos__done-vm.json", raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := svc.Call(context.Background(), "autoinstall/resume", map[string]any{"vm": vmKey}, nil); err == nil {
		t.Fatal("expected autoinstall/resume to reject already-completed checkpoint")
	}

	// Default download assets without pinned SHA-256 must fail BEFORE showing confirm dialog.
	if err := svc.Call(context.Background(), "autoinstall/downloadOCR", map[string]any{}, nil); err == nil {
		t.Fatal("expected downloadOCR without pinned SHA-256 to fail")
	}
	if confirmCalled {
		t.Fatal("host/ui.confirm must not be shown when asset specs fail validation")
	}

	var preflight map[string]any
	if err := svc.Call(context.Background(), "autoinstall/preflight", map[string]any{"vm": vmKey, "guest_lang": "zh-Hans:0"}, &preflight); err != nil {
		t.Fatalf("autoinstall/preflight: %v", err)
	}
	if canDL, ok := preflight["can_download_ocr"].(bool); !ok || canDL {
		t.Fatalf("expected can_download_ocr=false when default assets lack pinned SHA-256/DLL, got %+v", preflight)
	}
}

func TestServiceConcurrentStartSerializesPerVM(t *testing.T) {
	const vmKey = "builtin.driver.reims-macos:concurrent-start"
	dataDir := t.TempDir()
	var openCount atomic.Int32
	var inOpen atomic.Int32
	var maxConcurrentOpen atomic.Int32
	var enginesMu sync.Mutex
	var engines []*stubOCREngine

	svc := NewService(ServiceOptions{
		DataDir: dataDir,
		CallHost: func(ctx context.Context, method string, _ any, out any) error {
			switch method {
			case "host/console.screenshot":
				// Block cleanly until canceled so runners remain active until stopped.
				<-ctx.Done()
				return ctx.Err()
			default:
				return nil
			}
		},
		OpenOCR: func(_, _, _ string) (ocr.Engine, ocr.ProbeReport, error) {
			cur := inOpen.Add(1)
			for {
				prev := maxConcurrentOpen.Load()
				if cur <= prev || maxConcurrentOpen.CompareAndSwap(prev, cur) {
					break
				}
			}
			time.Sleep(25 * time.Millisecond)
			inOpen.Add(-1)
			openCount.Add(1)
			eng := &stubOCREngine{}
			enginesMu.Lock()
			engines = append(engines, eng)
			enginesMu.Unlock()
			return eng, ocr.ProbeReport{ActiveBackend: "stub"}, nil
		},
		RunnerOptions: runner.Options{DisableSleep: true},
	})
	defer svc.StopAll()

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[idx] = svc.Call(context.Background(), "autoinstall/start", runner.RunConfig{
				VM:          vmKey,
				Mode:        runner.ModeRecoveryOnly,
				GuestLang:   "zh-Hans:0",
				SLAAccepted: true,
			}, nil)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent start #%d failed: %v", i, err)
		}
	}
	if maxConcurrentOpen.Load() != 1 {
		t.Fatalf("same-VM concurrent starts must serialize OpenOCR, observed concurrency=%d", maxConcurrentOpen.Load())
	}
	if openCount.Load() != 2 {
		t.Fatalf("expected 2 serialized starts, got %d", openCount.Load())
	}
	var st runner.RunStatusView
	if err := svc.Call(context.Background(), "autoinstall/status", map[string]any{"vm": vmKey}, &st); err != nil {
		t.Fatalf("status after concurrent starts: %v", err)
	}
	if st.Status != runner.StatusRunning {
		t.Fatalf("expected final serialized runner to remain running, got %+v", st)
	}
	svc.StopAll()
	enginesMu.Lock()
	defer enginesMu.Unlock()
	for i, eng := range engines {
		if !eng.closed.Load() {
			t.Fatalf("OCR engine #%d leaked open after StopAll", i)
		}
	}
}
