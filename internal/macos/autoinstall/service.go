// Package autoinstall implements the official built-in local-vision macOS
// unattended installation engine for Reims-Go. It exposes the same JSON-RPC
// method contract as external auto-installer Sidecars so host UI, CLI,
// sessions, and DPAPI secret injection remain completely pluggable.
package autoinstall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/hostclient"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/ocr"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/rules"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/runner"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/vision"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

// ServiceOptions configures the in-process macOS auto-install service.
type ServiceOptions struct {
	DataDir       string
	CallHost      hostclient.CallHostFunc
	GetSetting    func(vmName, key string) (any, bool)
	OpenOCR       func(guestLang, dataDir, preferredBackend string) (ocr.Engine, ocr.ProbeReport, error)
	ProbeOCR      func(guestLang, dataDir, preferredBackend string) ocr.ProbeReport
	RunnerOptions runner.Options
}

// Service implements plugin.InProcessEndpoint for the built-in macOS
// auto-install plugin, coordinating per-VM runners, checkpoints, and OCR assets.
type Service struct {
	opts ServiceOptions
	host *hostclient.InProcessClient

	mu        sync.Mutex
	runners   map[string]*runner.Runner
	vmStartMu map[string]*sync.Mutex
	vmStopGen map[string]uint64
	wg        sync.WaitGroup
	closed    bool
}

// NewService constructs a ready-to-register in-process auto-install Service.
func NewService(opts ServiceOptions) *Service {
	if opts.OpenOCR == nil {
		opts.OpenOCR = ocr.Open
	}
	if opts.ProbeOCR == nil {
		opts.ProbeOCR = runner.ProbeOCR
	}
	return &Service{
		opts:      opts,
		host:      hostclient.NewInProcessClient(opts.CallHost),
		runners:   make(map[string]*runner.Runner),
		vmStartMu: make(map[string]*sync.Mutex),
		vmStopGen: make(map[string]uint64),
	}
}

func (s *Service) lockVMStart(vm string) *sync.Mutex {
	s.mu.Lock()
	if s.vmStartMu == nil {
		s.vmStartMu = make(map[string]*sync.Mutex)
	}
	m := s.vmStartMu[vm]
	if m == nil {
		m = &sync.Mutex{}
		s.vmStartMu[vm] = m
	}
	s.mu.Unlock()
	m.Lock()
	return m
}

func (s *Service) dataDir() string {
	return strings.TrimSpace(s.opts.DataDir)
}

func (s *Service) stringSetting(vmName, key string) string {
	if s.opts.GetSetting == nil {
		return ""
	}
	raw, ok := s.opts.GetSetting(vmName, key)
	if !ok || raw == nil {
		return ""
	}
	if str, ok := raw.(string); ok {
		return strings.TrimSpace(str)
	}
	return ""
}

func (s *Service) effectiveOCRBackend(explicit string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	return s.stringSetting("", "ocr_backend")
}

func (s *Service) effectiveCustomMirror(explicit string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	return s.stringSetting("", "custom_ocr_mirror")
}

func marshalParams(params any) (json.RawMessage, error) {
	switch v := params.(type) {
	case nil:
		return json.RawMessage("{}"), nil
	case json.RawMessage:
		if len(v) == 0 {
			return json.RawMessage("{}"), nil
		}
		return v, nil
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		return json.RawMessage(b), nil
	}
}

// Call dispatches a host-to-plugin `autoinstall/*` request using the same
// JSON contract as external L3 Sidecar auto-installers.
func (s *Service) Call(ctx context.Context, method string, params any, out any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	raw, err := marshalParams(params)
	if err != nil {
		return fmt.Errorf("marshal params for %s: %w", method, err)
	}

	var res any
	switch method {
	case "autoinstall/preflight":
		res, err = s.handlePreflight(ctx, raw)
	case "autoinstall/start":
		res, err = s.handleStart(ctx, raw)
	case "autoinstall/status":
		res, err = s.handleStatus(ctx, raw)
	case "autoinstall/resume":
		res, err = s.handleResume(ctx, raw)
	case "autoinstall/stop":
		res, err = s.handleStop(ctx, raw)
	case "autoinstall/diagnosticSummary":
		res, err = s.handleDiagnosticSummary(ctx, raw)
	case "autoinstall/downloadOCR":
		res, err = s.handleDownloadOCR(ctx, raw)
	case "autoinstall/importOCR":
		res, err = s.handleImportOCR(ctx, raw)
	default:
		return fmt.Errorf("unknown autoinstall method %q", method)
	}
	if err != nil {
		return err
	}
	if out != nil {
		b, err := json.Marshal(res)
		if err != nil {
			return fmt.Errorf("marshal response for %s: %w", method, err)
		}
		if err := json.Unmarshal(b, out); err != nil {
			return fmt.Errorf("decode response for %s: %w", method, err)
		}
	}
	return nil
}

// Notify handles fire-and-forget host notifications (`download/progress`,
// `console/userTakeover`, `session/stopped`, `session/paused`, `session/resumed`).
func (s *Service) Notify(method string, params any) {
	raw, err := marshalParams(params)
	if err != nil {
		return
	}
	switch method {
	case "download/progress":
		var ev pluginsdk.DownloadEvent
		if json.Unmarshal(raw, &ev) == nil {
			s.host.HandleDownloadProgress(ev)
		}
	case "console/userTakeover":
		var ev struct {
			VM     string `json:"vm"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(raw, &ev) == nil {
			vm := strings.TrimSpace(ev.VM)
			if vm == "" {
				return
			}
			s.mu.Lock()
			r := s.runners[vm]
			s.mu.Unlock()
			if r != nil {
				r.NotifyTakeover(ev.Reason)
			}
		}
	case "session/stopped":
		var ev struct {
			VM      string `json:"vm"`
			Reason  string `json:"reason"`
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &ev) == nil {
			vm := strings.TrimSpace(ev.VM)
			if vm == "" {
				return
			}
			s.mu.Lock()
			s.vmStopGen[vm]++
			r := s.runners[vm]
			delete(s.runners, vm)
			s.mu.Unlock()
			if ev.Reason == "confirmation_denied" || ev.Reason == "permission_denied" {
				msg := strings.TrimSpace(ev.Message)
				if msg == "" {
					msg = "Plugin permission denied; switched back to manual installation guide"
				}
				if r != nil {
					r.StopWithOutcome(runner.StatusFailed, ev.Reason, msg)
				} else {
					_ = runner.MarkCheckpointOutcome(s.dataDir(), vm, runner.StatusFailed, ev.Reason, msg)
				}
			} else {
				if r != nil {
					r.Stop()
				} else {
					_ = runner.MarkCheckpointStopped(s.dataDir(), vm, "Stopped by user")
				}
			}
		}
	case "session/paused":
		var ev struct {
			VM     string `json:"vm"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(raw, &ev) == nil {
			vm := strings.TrimSpace(ev.VM)
			if vm == "" {
				return
			}
			s.mu.Lock()
			r := s.runners[vm]
			s.mu.Unlock()
			if r != nil {
				r.PauseByUser(ev.Reason)
			}
		}
	case "session/resumed":
		var ev struct {
			VM string `json:"vm"`
		}
		if json.Unmarshal(raw, &ev) == nil {
			vm := strings.TrimSpace(ev.VM)
			if vm == "" {
				return
			}
			s.mu.Lock()
			r := s.runners[vm]
			s.mu.Unlock()
			if r != nil {
				r.Resume()
			}
		}
	}
}

func (s *Service) handlePreflight(_ context.Context, raw json.RawMessage) (any, error) {
	var req struct {
		VM         string `json:"vm"`
		GuestLang  string `json:"guest_lang"`
		OCRBackend string `json:"ocr_backend"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(req.GuestLang) == "" {
		req.GuestLang = "zh-Hans:0"
	}
	vm := strings.TrimSpace(req.VM)
	backend := s.effectiveOCRBackend(req.OCRBackend)
	probe := s.opts.ProbeOCR(req.GuestLang, s.dataDir(), backend)
	cp, hasCheckpoint := runner.LoadCheckpoint(s.dataDir(), vm)
	resumable := hasCheckpoint && (cp.Status == runner.StatusPausedForUser || cp.Status == runner.StatusRunning)
	return map[string]any{
		"ready":                 probe.ActiveBackend != "missing" && !probe.NeedsRapidOCRDownload && !probe.NeedsRapidOCRImport,
		"ocr":                   probe,
		"can_download_ocr":      ocr.HasPinnedDefaultRapidOCRAssets(),
		"has_resume_checkpoint": resumable,
		"filevault_forced_off":  true,
		"requires_ascii_inputs": true,
	}, nil
}

func (s *Service) handleStart(_ context.Context, raw json.RawMessage) (any, error) {
	var cfg runner.RunConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	cfg.OCRBackend = s.effectiveOCRBackend(cfg.OCRBackend)
	cfg.CustomOCRMirror = s.effectiveCustomMirror(cfg.CustomOCRMirror)
	if err := runner.ValidateConfig(&cfg); err != nil {
		return nil, err
	}

	// Serialize starts per VM so concurrent autoinstall/start calls cannot race
	// to kill each other's newly returned runner or interleave EndSession/BeginSession.
	vmMu := s.lockVMStart(cfg.VM)
	defer vmMu.Unlock()

	// Stop and await any previous runner for the same VM BEFORE opening the new
	// one so its deferred EndSession cannot race with the replacement session.
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errors.New("autoinstall service is stopped")
	}
	startGen := s.vmStopGen[cfg.VM]
	prev := s.runners[cfg.VM]
	delete(s.runners, cfg.VM)
	s.mu.Unlock()
	if prev != nil {
		prev.Stop()
		prev.Wait()
	}

	eng, probe, err := s.opts.OpenOCR(cfg.GuestLang, s.dataDir(), cfg.OCRBackend)
	if err != nil {
		return nil, fmt.Errorf("ocr_unavailable: %w (probe=%+v)", err, probe)
	}
	ruleEng, err := rules.LoadEngine(s.dataDir())
	if err != nil {
		_ = eng.Close()
		return nil, err
	}
	loc := vision.NewLocalLocator(eng)
	r, err := runner.New(s.host, loc, ruleEng, s.dataDir(), cfg, s.opts.RunnerOptions)
	if err != nil {
		_ = eng.Close()
		return nil, err
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = eng.Close()
		return nil, errors.New("autoinstall service is stopped")
	}
	if s.vmStopGen[cfg.VM] != startGen {
		s.mu.Unlock()
		_ = eng.Close()
		return nil, errors.New("autoinstall start canceled by concurrent stop")
	}
	s.wg.Add(1)
	r.SetOnDone(func() {
		_ = eng.Close()
		s.wg.Done()
	})
	s.runners[cfg.VM] = r
	r.Start(context.Background())
	s.mu.Unlock()
	return r.Status(), nil
}

func (s *Service) handleStatus(_ context.Context, raw json.RawMessage) (any, error) {
	var req struct {
		VM string `json:"vm"`
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &req)
	}
	if vm := strings.TrimSpace(req.VM); vm != "" {
		s.mu.Lock()
		r := s.runners[vm]
		s.mu.Unlock()
		if r != nil {
			return r.Status(), nil
		}
		if cp, ok := runner.LoadCheckpoint(s.dataDir(), vm); ok {
			st := cp.Status
			msg := cp.Message
			// No live runner exists in memory after an app restart or plugin toggle:
			// never report a stale on-disk "running" checkpoint as active.
			if st == runner.StatusRunning {
				st = runner.StatusStopped
				msg = "上次自动安装已中断，可点击开始自动安装继续"
			}
			return runner.RunStatusView{
				VM:                   cp.VM,
				Stage:                cp.Stage,
				Status:               st,
				Message:              msg,
				PauseReason:          cp.PauseReason,
				UnknownPageSummary:   cp.UnknownPageSummary,
				MatchedRules:         cp.MatchedRules,
				FinishInstallDone:    cp.FinishInstallDone,
				SaveUnlockCredential: cp.Config.SaveUnlockCredential,
				StartedAt:            cp.StartedAt.Format("2006-01-02T15:04:05Z07:00"),
				UpdatedAt:            cp.UpdatedAt.Format("2006-01-02T15:04:05Z07:00"),
			}, nil
		}
		return runner.RunStatusView{VM: vm, Status: runner.StatusIdle}, nil
	}
	s.mu.Lock()
	live := make(map[string]runner.RunStatusView, len(s.runners))
	for vm, r := range s.runners {
		if r != nil {
			live[vm] = r.Status()
		}
	}
	s.mu.Unlock()
	out := make([]runner.RunStatusView, 0, len(live))
	for _, st := range live {
		out = append(out, st)
	}
	for _, cp := range runner.ListCheckpoints(s.dataDir()) {
		if _, exists := live[cp.VM]; exists {
			continue
		}
		st := cp.Status
		msg := cp.Message
		if st == runner.StatusRunning {
			st = runner.StatusStopped
			msg = "上次自动安装已中断，可点击开始自动安装继续"
		}
		out = append(out, runner.RunStatusView{
			VM:                   cp.VM,
			Stage:                cp.Stage,
			Status:               st,
			Message:              msg,
			PauseReason:          cp.PauseReason,
			UnknownPageSummary:   cp.UnknownPageSummary,
			MatchedRules:         cp.MatchedRules,
			FinishInstallDone:    cp.FinishInstallDone,
			SaveUnlockCredential: cp.Config.SaveUnlockCredential,
			StartedAt:            cp.StartedAt.Format("2006-01-02T15:04:05Z07:00"),
			UpdatedAt:            cp.UpdatedAt.Format("2006-01-02T15:04:05Z07:00"),
		})
	}
	return map[string]any{"runs": out}, nil
}

func (s *Service) handleResume(_ context.Context, raw json.RawMessage) (any, error) {
	var req struct {
		VM string `json:"vm"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	vm := strings.TrimSpace(req.VM)
	if vm == "" {
		return nil, errors.New("vm reference is required")
	}
	s.mu.Lock()
	r := s.runners[vm]
	s.mu.Unlock()
	if r != nil {
		cur := r.Status()
		if cur.Status == runner.StatusPausedForUser || cur.Status == runner.StatusRunning {
			r.Resume()
			return r.Status(), nil
		}
		return nil, errors.New("no paused auto-install session found for VM")
	}
	// If the app restarted or plugin was re-enabled after saving an active/paused checkpoint, restart from it.
	if cp, ok := runner.LoadCheckpoint(s.dataDir(), vm); ok && (cp.Status == runner.StatusPausedForUser || cp.Status == runner.StatusRunning) {
		b, _ := json.Marshal(cp.Config)
		return s.handleStart(context.Background(), b)
	}
	return nil, errors.New("no paused auto-install session found for VM")
}

func (s *Service) handleStop(_ context.Context, raw json.RawMessage) (any, error) {
	var req struct {
		VM string `json:"vm"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	vm := strings.TrimSpace(req.VM)
	s.mu.Lock()
	s.vmStopGen[vm]++
	r := s.runners[vm]
	delete(s.runners, vm)
	s.mu.Unlock()
	if r != nil {
		r.Stop()
		r.Wait()
	}
	_ = runner.MarkCheckpointStopped(s.dataDir(), vm, "Stopped by user")
	return map[string]any{"ok": true}, nil
}

// StopAll cancels and waits for every running auto-install worker so disabling
// the built-in plugin leaves zero goroutines, sessions, or open OCR handles.
func (s *Service) StopAll() {
	s.mu.Lock()
	s.closed = true
	list := make([]*runner.Runner, 0, len(s.runners))
	for vm, r := range s.runners {
		delete(s.runners, vm)
		if r != nil {
			list = append(list, r)
		}
	}
	s.mu.Unlock()
	for _, r := range list {
		r.Stop()
	}
	for _, r := range list {
		r.Wait()
	}
	s.wg.Wait()
}

func (s *Service) handleDiagnosticSummary(_ context.Context, raw json.RawMessage) (any, error) {
	var req struct {
		VM string `json:"vm"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	stAny, err := s.handleStatus(context.Background(), raw)
	if err != nil {
		return nil, err
	}
	st, _ := stAny.(runner.RunStatusView)
	return map[string]any{
		"vm":                   st.VM,
		"stage":                st.Stage,
		"status":               st.Status,
		"pause_reason":         st.PauseReason,
		"unknown_page_summary": st.UnknownPageSummary,
		"matched_rules":        st.MatchedRules,
	}, nil
}

func (s *Service) handleDownloadOCR(ctx context.Context, raw json.RawMessage) (any, error) {
	var req struct {
		CustomMirror string          `json:"custom_mirror"`
		Assets       []ocr.AssetSpec `json:"assets"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
	}
	assets := req.Assets
	if len(assets) == 0 {
		assets = ocr.DefaultRapidOCRAssets()
	}
	// Validate asset specs BEFORE showing a host confirmation dialog so users
	// are never prompted only to fail immediately on missing pinned digests.
	for _, spec := range assets {
		if strings.TrimSpace(spec.Name) == "" {
			return nil, errors.New("asset name is required")
		}
		if strings.TrimSpace(spec.SHA256) == "" {
			return nil, fmt.Errorf("asset %s requires a pinned SHA-256 digest before downloading (or import an offline .zip bundle)", spec.Name)
		}
	}
	customMirror := s.effectiveCustomMirror(req.CustomMirror)
	confirmRes, err := s.host.Confirm(ctx, pluginsdk.ConfirmRequest{
		Title:        "Download RapidOCR ONNX Fallback",
		Message:      "Windows OCR language pack is missing for the guest language. Download Apache-2.0 RapidOCR ONNX models (~25 MB) into plugin private storage?",
		ConfirmLabel: "Download",
		CancelLabel:  "Cancel",
	})
	if err != nil {
		return nil, err
	}
	if !confirmRes.Approved {
		return nil, errors.New("confirmation_denied: user declined RapidOCR download")
	}
	destDir := filepath.Join(s.dataDir(), "ocr")
	var downloaded []string
	for _, spec := range assets {
		p, err := ocr.FetchAssetWithFallback(ctx, s.host, destDir, spec, customMirror)
		if err != nil {
			return nil, err
		}
		downloaded = append(downloaded, filepath.Base(p))
	}
	return map[string]any{"ok": true, "files": downloaded, "installed": ocr.IsRapidOCRInstalled(s.dataDir())}, nil
}

func (s *Service) handleImportOCR(_ context.Context, raw json.RawMessage) (any, error) {
	var req struct {
		ZipPath string `json:"zip_path"`
		SHA256  string `json:"sha256"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	dir, err := ocr.ImportOfflineBundle(req.ZipPath, s.dataDir(), req.SHA256)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "ocr_dir": dir, "installed": ocr.IsRapidOCRInstalled(s.dataDir())}, nil
}
