package guesttools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	clipboardAppliedPath   = "/v1/clipboard/applied"
	clipboardAckHeader     = "X-Reims-Clipboard-Ack"
	clipboardWindowHeader  = "X-Reims-Clipboard-Generation"
	clipboardRequestHeader = "X-Reims-Clipboard-Request"
	clipboardRecheckHeader = "X-Reims-Clipboard-Recheck"
)

type guestClipboardStamp struct {
	window uint64
	seq    uint32
	hash   string
}

type guestClipboardDelivery struct {
	ticket  string
	window  uint64
	wanted  guestClipboardStamp
	offered guestClipboardStamp
	applied guestClipboardStamp
}

type guestClipboardOffer struct {
	ticket string
	window uint64
}

// clipboardWindowVMLocked resolves an authenticated view of the active app
// window. The caller holds s.mu for reading or writing.
func (s *Server) clipboardWindowVMLocked(vm *registeredVM) *registeredVM {
	cur := s.vms[vm.key]
	if cur == nil || cur.token != vm.token || cur.windowReportGen == 0 {
		return nil
	}
	return cur
}

func (s *Server) windowClipboardActive(vm *registeredVM) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.clipboardWindowVMLocked(vm) != nil
}

// offerGuestClipboard marks only snapshots currently requested by a paste.
// For unchanged content, the caller asks the agent to recheck its own
// pasteboard without overwriting a newer local selection.
func (s *Server) offerGuestClipboard(vm *registeredVM, seq uint32, hash string, recheck, expired bool) guestClipboardOffer {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.clipboardWindowVMLocked(vm)
	if cur == nil || !s.effectiveClipboardPolicyLocked(vm.key).allowsHostToGuest() {
		return guestClipboardOffer{}
	}
	stamp := guestClipboardStamp{window: cur.windowReportGen, seq: seq, hash: hash}
	delivery := &cur.clipboardDelivery
	if delivery.ticket == "" || delivery.wanted != stamp || delivery.applied == stamp ||
		(recheck && delivery.offered == stamp && !expired) {
		return guestClipboardOffer{}
	}
	delivery.offered = stamp
	return guestClipboardOffer{ticket: delivery.ticket, window: delivery.window}
}

func (s *Server) handleClipboardApplied(w http.ResponseWriter, r *http.Request) {
	vm := s.authenticate(r)
	if vm == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	seq, seqErr := strconv.ParseUint(r.Header.Get("X-Clip-Seq"), 10, 32)
	window, windowErr := strconv.ParseUint(r.Header.Get(clipboardWindowHeader), 10, 64)
	hash := r.Header.Get("X-Clip-Hash")
	ticket := r.Header.Get(clipboardRequestHeader)
	if seqErr != nil || windowErr != nil || window == 0 || len(hash) != 64 || ticket == "" || len(ticket) > 128 {
		http.Error(w, "invalid clipboard acknowledgment", http.StatusBadRequest)
		return
	}
	if _, err := hex.DecodeString(hash); err != nil {
		http.Error(w, "invalid clipboard acknowledgment", http.StatusBadRequest)
		return
	}
	stamp := guestClipboardStamp{window: window, seq: uint32(seq), hash: hash}
	hostSeq := s.clip.SequenceNumber()
	s.mu.Lock()
	cur := s.clipboardWindowVMLocked(vm)
	accepted := cur != nil && cur.windowReportGen == stamp.window && hostSeq == stamp.seq && cur.clipboardDelivery.ticket == ticket &&
		cur.clipboardDelivery.wanted == stamp && cur.clipboardDelivery.offered == stamp &&
		s.effectiveClipboardPolicyLocked(vm.key).allowsHostToGuest()
	changed := accepted && cur.clipboardDelivery.applied != stamp
	if changed {
		cur.clipboardDelivery.applied = stamp
	}
	s.mu.Unlock()
	if !accepted {
		http.Error(w, "clipboard acknowledgment expired", http.StatusConflict)
		return
	}
	if changed {
		s.broadcastClipChange()
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) beginGuestClipboardWait(vmKey string) (guestClipboardOffer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vm := s.vms[vmKey]
	if vm == nil || vm.windowReportGen == 0 || !s.effectiveClipboardPolicyLocked(vmKey).allowsHostToGuest() {
		return guestClipboardOffer{}, nil
	}
	if vm.clipboardDelivery.ticket != "" && vm.clipboardDelivery.window == vm.windowReportGen {
		return guestClipboardOffer{}, errors.New("guest clipboard paste is already pending")
	}
	request := guestClipboardOffer{ticket: rand.Text(), window: vm.windowReportGen}
	vm.clipboardDelivery = guestClipboardDelivery{ticket: request.ticket, window: request.window}
	return request, nil
}

func (s *Server) endGuestClipboardWait(vmKey string, request guestClipboardOffer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if vm := s.vms[vmKey]; vm != nil && vm.clipboardDelivery.ticket == request.ticket {
		vm.clipboardDelivery = guestClipboardDelivery{}
	}
}

// WaitForGuestClipboard waits until the active app window's guest agent has
// applied the newest eligible host clipboard snapshot. Disabled or ineligible
// clipboard data leaves the guest's ordinary Paste behavior available.
func (s *Server) WaitForGuestClipboard(ctx context.Context, vmKey string) error {
	vmKey = normalizeVMRegistryKey(vmKey)
	request, err := s.beginGuestClipboardWait(vmKey)
	if err != nil || request.ticket == "" {
		return err
	}
	defer s.endGuestClipboardWait(vmKey, request)
	// The watcher also wakes the wait, but an independent sample covers a
	// concurrent change during server startup or registration teardown.
	tick := time.NewTicker(150 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		changed := s.clipNotifyChan()
		policy := s.EffectiveClipboardPolicy(vmKey)
		if !policy.allowsHostToGuest() {
			return nil
		}
		payload, seq, hash, err := s.readClipboardForSync(policy.SyncImages, policy.SyncFiles)
		if err != nil {
			return err
		}
		_, hash = s.clipboardForGuest(vmKey, payload, seq, hash, policy.SyncFiles, policy.SyncImages, policy.MaxImageBytes)
		stamp := guestClipboardStamp{window: request.window, seq: seq, hash: hash}
		if seq != s.clip.SequenceNumber() {
			continue
		}
		s.mu.Lock()
		vm := s.vms[vmKey]
		active := vm != nil && vm.windowReportGen == request.window && vm.clipboardDelivery.ticket == request.ticket
		currentPolicy := s.effectiveClipboardPolicyLocked(vmKey)
		var pendingChanged, applied bool
		if active && currentPolicy == policy {
			delivery := &vm.clipboardDelivery
			if pendingChanged = delivery.wanted != stamp; pendingChanged {
				delivery.wanted = stamp
				delivery.offered = guestClipboardStamp{}
				delivery.applied = guestClipboardStamp{}
			}
			applied = delivery.applied == stamp
		}
		s.mu.Unlock()
		if !active {
			return errors.New("guest clipboard window is no longer active")
		}
		if currentPolicy != policy || seq != s.clip.SequenceNumber() {
			continue
		}
		if applied || hash == "" {
			return ctx.Err()
		}
		if pendingChanged {
			s.broadcastClipChange()
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		case <-tick.C:
		}
	}
}

// PrepareGuestClipboardPaste holds the per-VM text injection lock from
// readiness check through actual Paste dispatch. Always call the returned
// release function on success.
func (s *Server) PrepareGuestClipboardPaste(ctx context.Context, vmKey string) (release func(), err error) {
	vmKey = normalizeVMRegistryKey(vmKey)
	s.mu.RLock()
	vm := s.vms[vmKey]
	var token string
	if vm != nil {
		token = vm.token
	}
	s.mu.RUnlock()
	if vm == nil {
		return nil, ErrGuestToolsNotConnected
	}
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for !vm.injectMu.TryLock() {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
	release = sync.OnceFunc(vm.injectMu.Unlock)
	s.mu.RLock()
	current := s.vms[vmKey] == vm && vm.token == token
	s.mu.RUnlock()
	if !current {
		release()
		return nil, ErrGuestToolsNotConnected
	}
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	if err := s.WaitForGuestClipboard(ctx, vmKey); err != nil {
		release()
		return nil, err
	}
	s.mu.RLock()
	current = s.vms[vmKey] == vm && vm.token == token
	s.mu.RUnlock()
	if !current {
		release()
		return nil, ErrGuestToolsNotConnected
	}
	return release, nil
}
