package guesttools

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const MaxHostDropBodyBytes = 256 << 10
const MaxHostDropPaths = 64

var ErrInvalidHostDrop = errors.New("invalid host drop")

type HostDropRequest struct {
	DisplayIndex int      `json:"display_index"`
	NormX        float64  `json:"norm_x"`
	NormY        float64  `json:"norm_y"`
	InImage      bool     `json:"in_image"`
	Paths        []string `json:"paths"`
	Text         string   `json:"text,omitempty"`
}

type HostDropResult struct {
	DropID    string   `json:"drop_id"`
	Delivered []string `json:"delivered"`
	Skipped   []string `json:"skipped,omitempty"`
	Mode      string   `json:"mode"`
}

func (s *Server) HostDropToken(driverID, vmName string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if vm := s.vms[vmRegistryKey(driverID, vmName)]; vm != nil {
		return vm.hostDropToken
	}
	return ""
}

func (s *Server) authenticateHostDrop(r *http.Request) (string, string) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(token) != 64 {
		return "", ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, vm := range s.vms {
		if subtle.ConstantTimeCompare([]byte(token), []byte(vm.hostDropToken)) == 1 {
			return vm.key, vm.name
		}
	}
	return "", ""
}

func (s *Server) SetHostDropHandler(fn func(context.Context, string, string, HostDropRequest) (HostDropResult, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onHostDrop = fn
}

func (s *Server) handleHostDrop(w http.ResponseWriter, r *http.Request) {
	key, name := s.authenticateHostDrop(r)
	if key == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxHostDropBodyBytes+1))
	if err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if len(body) > MaxHostDropBodyBytes {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	var req HostDropRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || req.DisplayIndex < 0 ||
		math.IsNaN(req.NormX) || math.IsInf(req.NormX, 0) || math.IsNaN(req.NormY) || math.IsInf(req.NormY, 0) ||
		!((len(req.Paths) > 0 && len(req.Paths) <= MaxHostDropPaths && req.Text == "") ||
			(len(req.Paths) == 0 && req.Text != "" && len(req.Text) <= MaxTextInputBytes && utf8.Valid(body) && utf8.ValidString(req.Text))) {
		http.Error(w, "invalid host drop", http.StatusBadRequest)
		return
	}
	req.NormX = min(1, max(0, req.NormX))
	req.NormY = min(1, max(0, req.NormY))
	s.mu.RLock()
	fn := s.onHostDrop
	s.mu.RUnlock()
	if fn == nil {
		http.Error(w, "host drop unavailable", http.StatusServiceUnavailable)
		return
	}
	result, err := fn(r.Context(), key, name, req)
	if errors.Is(err, ErrInvalidHostDrop) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, "host drop failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(result)
}

const (
	DropEventTTL         = 60 * time.Second
	MaxPendingDropEvents = 32
	MaxDropAckBodyBytes  = 64 << 10
)

type DropEvent struct {
	Kind         string    `json:"kind,omitempty"`
	Text         string    `json:"text,omitempty"`
	WebDAVDrop   bool      `json:"webdav_drop,omitempty"`
	DropID       string    `json:"drop_id"`
	DisplayIndex int       `json:"display_index"`
	NormX        float64   `json:"norm_x"`
	NormY        float64   `json:"norm_y"`
	InImage      bool      `json:"in_image"`
	Items        []string  `json:"items"`
	TargetPaths  []string  `json:"target_paths,omitempty"`
	CreatedAt    time.Time `json:"-"`
}

type DropEventAck struct {
	DropID      string   `json:"drop_id"`
	Status      string   `json:"status"`
	TargetKind  string   `json:"target_kind"`
	TargetLabel string   `json:"target_label,omitempty"`
	PlacedNames []string `json:"placed_names,omitempty"`
	Error       string   `json:"error,omitempty"`
}

func (s *Server) SetDropAckHandler(fn func(vmKey, vmName string, ack DropEventAck)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onDropAck = fn
}

func (s *Server) HasDropEventListener(vmKey string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cur := s.vms[normalizeVMRegistryKey(vmKey)]
	return cur != nil && cur.drops.ready()
}

func (vm *registeredVM) pruneDropEvents(now time.Time) {
	vm.drops.pending = slices.DeleteFunc(vm.drops.pending, func(ev *DropEvent) bool {
		return now.Sub(ev.CreatedAt) > DropEventTTL
	})
	for id, ev := range vm.drops.active {
		if now.Sub(ev.CreatedAt) > DropEventTTL {
			delete(vm.drops.active, id)
		}
	}
}

func (s *Server) EnqueueDropEvent(vmKey string, ev DropEvent) bool {
	return s.EnqueueRequestDrop(nil, vmKey, ev)
}
func (s *Server) EnqueueRequestDrop(ctx context.Context, vmKey string, ev DropEvent) bool {
	s.mu.Lock()
	var evicted *DropEvent
	var evictedName string
	notify := s.onDropAck
	defer func() {
		s.mu.Unlock()
		if evicted != nil && notify != nil {
			notify(normalizeVMRegistryKey(vmKey), evictedName, DropEventAck{
				DropID: evicted.DropID, Status: "failed", TargetKind: "cancelled",
				Error: "drop queue full; event discarded before delivery",
			})
		}
	}()
	vm := s.vms[normalizeVMRegistryKey(vmKey)]
	if ev.Kind == "" {
		ev.Kind = "files"
	}
	if vm == nil || ctx != nil && !vm.matchesRequest(ctx) || ev.DropID == "" || !((ev.Kind == "files" && len(ev.Items) > 0) || (ev.Kind == "text" && ev.Text != "")) {
		return false
	}
	now := time.Now()
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = now
	}
	ev.Items = slices.Clone(ev.Items)
	if len(ev.TargetPaths) > 0 {
		ev.TargetPaths = slices.Clone(ev.TargetPaths)
	}
	vm.pruneDropEvents(now)
	if len(vm.drops.pending) >= MaxPendingDropEvents {
		evicted, evictedName = vm.drops.pending[0], vm.name
		vm.drops.pending = slices.Delete(vm.drops.pending, 0, 1)
	}
	vm.drops.enqueue(&ev)
	return true
}

func (s *Server) handleDropEvents(w http.ResponseWriter, r *http.Request) {
	item := pollGuestInput(s, w, r,
		func(vm *registeredVM) *inputQueue[DropEvent] { return &vm.drops },
		func(item *DropEvent) string { return item.DropID }, func(vm *registeredVM) { vm.pruneDropEvents(time.Now()) })
	if item != nil {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(item)
	}
}

func (s *Server) handleDropEventsAck(w http.ResponseWriter, r *http.Request) {
	vmSnap := s.authenticate(r)
	if vmSnap == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxDropAckBodyBytes+1))
	if err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if len(body) > MaxDropAckBodyBytes {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	var ack DropEventAck
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&ack) != nil || dec.Decode(new(any)) != io.EOF || ack.DropID == "" ||
		!slices.Contains([]string{"placed", "pasted", "cancelled", "fallback_share", "failed"}, ack.Status) ||
		!slices.Contains([]string{"desktop", "finder_window", "finder_folder", "photos", "window", "share", "cancelled"}, ack.TargetKind) {
		http.Error(w, "invalid drop acknowledgement", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	active := false
	if cur := s.vms[vmSnap.key]; cur != nil && cur.token == vmSnap.token {
		cur.pruneDropEvents(time.Now())
		_, active = cur.drops.active[ack.DropID]
		delete(cur.drops.active, ack.DropID)
	}
	fn := s.onDropAck
	s.mu.Unlock()
	if active && fn != nil {
		fn(vmSnap.key, vmSnap.name, ack)
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) RegisterDropShare(vmKey, dropID string, entries []DropShareEntry) bool {
	return s.RegisterRequestShare(nil, vmKey, dropID, entries)
}
func (s *Server) RegisterRequestShare(ctx context.Context, vmKey, dropID string, entries []DropShareEntry) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	vm := s.vms[normalizeVMRegistryKey(vmKey)]
	return vm != nil && (ctx == nil || vm.matchesRequest(ctx)) && vm.dropShares.register(dropID, entries)
}

func (s *Server) ensureClipboardShare(vmKey, dropID string, entries []DropShareEntry) bool {
	key := normalizeVMRegistryKey(vmKey)
	s.mu.RLock()
	defer s.mu.RUnlock()
	vm := s.vms[key]
	return vm != nil && s.effectiveClipboardPolicyLocked(key).allowsHostToGuestFiles() && vm.dropShares.ensure(dropID, entries)
}

func (s *Server) RevokeDropShare(vmKey, dropID string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if vm := s.vms[normalizeVMRegistryKey(vmKey)]; vm != nil {
		vm.dropShares.revoke(dropID)
	}
}

func (s *Server) SetDropPasteHandler(fn func(ctx context.Context, vmKey, vmName, dropID string, displayIndex int, normX, normY float64, activateClick bool, commandKey string, focusWait time.Duration) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onDropPaste = fn
}

func (s *Server) handleDropWebDAV(w http.ResponseWriter, r *http.Request) {
	vm := s.authenticate(r)
	if vm == nil {
		w.Header().Set("WWW-Authenticate", `Basic realm="ReimsDrop"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	trimmed := strings.TrimPrefix(r.URL.Path, "/dav-drop/")
	vmPart, _, _ := strings.Cut(trimmed, "/")
	if vmPart != vm.name {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if !allowPROPFINDDepth(w, r) || !allowReadOnlyDAV(w, r) {
		return
	}
	vm.dropDAVHandler.ServeHTTP(w, r)
}

func (s *Server) handleDropFile(w http.ResponseWriter, r *http.Request) {
	vm := s.authenticate(r)
	if vm == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	q := r.URL.Query()
	serveDropFile(vm.dropDAVHandler.FileSystem, w, r, q.Get("drop_id"), q.Get("path"))
}

func (s *Server) handleDropEventsPaste(w http.ResponseWriter, r *http.Request) {
	snap := s.authenticate(r)
	if snap == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxDropAckBodyBytes+1))
	if err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if len(body) > MaxDropAckBodyBytes {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	var req struct {
		DropID        string `json:"drop_id"`
		ActivateClick bool   `json:"activate_click,omitempty"`
		CommandKey    string `json:"command_key,omitempty"`
		FocusWaitMS   int    `json:"focus_wait_ms,omitempty"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || req.DropID == "" ||
		req.FocusWaitMS < 0 || req.FocusWaitMS > 500 {
		http.Error(w, "invalid paste request", http.StatusBadRequest)
		return
	}
	switch req.CommandKey {
	case "":
		req.CommandKey = "meta_l"
	case "meta_l", "meta_r", "alt", "alt_r", "ctrl", "ctrl_r", "shift", "shift_r", "caps_lock":
	default:
		http.Error(w, "invalid paste request", http.StatusBadRequest)
		return
	}
	s.mu.RLock()
	vm := s.vms[snap.key]
	s.mu.RUnlock()
	if vm == nil {
		http.NotFound(w, r)
		return
	}
	vm.injectMu.Lock()
	defer vm.injectMu.Unlock()

	s.mu.Lock()
	var ev *DropEvent
	if s.vms[snap.key] == vm && vm.token == snap.token {
		vm.pruneDropEvents(time.Now())
		ev = vm.drops.active[req.DropID]
	}
	fn, settle := s.onDropPaste, s.dropPasteSettle
	s.mu.Unlock()
	if ev == nil {
		http.NotFound(w, r)
		return
	}
	if fn == nil {
		http.Error(w, "drop paste unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Context().Err() != nil {
		return
	}
	if err := fn(r.Context(), snap.key, snap.name, ev.DropID, ev.DisplayIndex, ev.NormX, ev.NormY, req.ActivateClick, req.CommandKey, time.Duration(req.FocusWaitMS)*time.Millisecond); err != nil {
		http.Error(w, "drop paste failed", http.StatusInternalServerError)
		return
	}
	if settle <= 0 {
		settle = 500 * time.Millisecond
	}
	timer := time.NewTimer(settle)
	defer timer.Stop()
	select {
	case <-r.Context().Done():
	case <-timer.C:
		w.WriteHeader(http.StatusOK)
	}
}
