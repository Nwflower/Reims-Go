package guesttools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// SetHostTextHandler registers a callback invoked when a host-side window hook
// (e.g. reims-vgpu-window WM_CHAR bridge) submits Unicode text to POST /v1/host-text.
func (s *Server) SetHostTextHandler(fn func(vmKey, vmName, text string)) {
	s.mu.Lock()
	s.onHostText = fn
	s.mu.Unlock()
}

// InjectText delivers arbitrary UTF-8 text (including CJK/emoji) into a running
// macOS VM without Accessibility permissions:
//   - Guest Tools v3 (preferred): pushes text over /v1/text-input, waits for
//     the guest to stage the text and POST /v1/text-input/ack, invokes pasteFn
//     (QMP Command+V), waits briefly for the focused app to consume NSPasteboard,
//     then unblocks the ack so the guest restores its previous clipboard.
//   - Guest Tools v2 (fallback): serves a one-shot clipboard override on
//     /v1/clipboard without mutating the Windows clipboard, wakes the v2
//     long-poll immediately, waits for pbcopy, then invokes pasteFn.
func (s *Server) InjectText(ctx context.Context, vmName, text string, pasteFn func(context.Context) error) (string, error) {
	if text == "" {
		return "", errors.New("empty text")
	}
	if len(text) > MaxTextInputBytes {
		return "", fmt.Errorf("text exceeds %d byte limit", MaxTextInputBytes)
	}
	if !utf8.ValidString(text) {
		return "", errors.New("text must be valid UTF-8")
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")

	vmName = normalizeVMRegistryKey(vmName)
	s.mu.RLock()
	vm := s.vms[vmName]
	s.mu.RUnlock()
	if vm == nil {
		return "", ErrGuestToolsNotConnected
	}

	// Serialize per-VM injections so staging one phrase cannot interrupt another paste.
	vm.injectMu.Lock()
	defer vm.injectMu.Unlock()

	s.mu.Lock()
	v3Ready := vm.textWaiters > 0 || (!vm.lastTextPoll.IsZero() && time.Since(vm.lastTextPoll) <= 35*time.Second)
	connected := !vm.lastSeen.IsZero() && time.Since(vm.lastSeen) <= 15*time.Second
	if v3Ready {
		vm.textSeq++
		id := strconv.FormatUint(vm.textSeq, 10)
		item := &pendingTextInput{
			id:     id,
			text:   text,
			ackCh:  make(chan struct{}),
			doneCh: make(chan struct{}),
		}
		vm.textQueue = append(vm.textQueue, item)
		if vm.textNotify != nil {
			close(vm.textNotify)
		}
		vm.textNotify = make(chan struct{})
		s.mu.Unlock()

		defer func() {
			s.mu.Lock()
			delete(vm.textActive, item.id)
			for i, q := range vm.textQueue {
				if q == item {
					vm.textQueue = append(vm.textQueue[:i], vm.textQueue[i+1:]...)
					break
				}
			}
			s.mu.Unlock()
			select {
			case <-item.doneCh:
			default:
				close(item.doneCh)
			}
		}()

		timer := time.NewTimer(4 * time.Second)
		defer timer.Stop()
		select {
		case <-item.ackCh:
		case <-timer.C:
			return "v3", errors.New("timed out waiting for guest tools to receive text")
		case <-ctx.Done():
			return "v3", ctx.Err()
		}

		var pasteErr error
		if pasteFn != nil {
			pasteErr = pasteFn(ctx)
		}
		if pasteErr == nil {
			select {
			case <-time.After(120 * time.Millisecond):
			case <-ctx.Done():
			}
		}
		return "v3", pasteErr
	}

	if !connected {
		s.mu.Unlock()
		return "", ErrGuestToolsNotConnected
	}

	// Guest Tools v2 fallback: serve one-shot override via /v1/clipboard.
	ov := &pendingClipOverride{
		text:     text,
		hash:     textHash(text),
		servedCh: make(chan struct{}),
	}
	vm.clipOverride = ov
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		if vm.clipOverride == ov {
			vm.clipOverride = nil
		}
		s.mu.Unlock()
	}()

	s.broadcastClipChange()
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	select {
	case <-ov.servedCh:
	case <-timer.C:
		return "v2", errors.New("timed out waiting for guest tools v2 clipboard poll")
	case <-ctx.Done():
		return "v2", ctx.Err()
	}

	// Give macOS guest-tools.sh time to finish `pbcopy < "$clip_out"`.
	select {
	case <-time.After(110 * time.Millisecond):
	case <-ctx.Done():
		return "v2", ctx.Err()
	}
	if pasteFn != nil {
		return "v2", pasteFn(ctx)
	}
	return "v2", nil
}

func (s *Server) handleTextInput(w http.ResponseWriter, r *http.Request) {
	vmSnap := s.authenticate(r)
	if vmSnap == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	waitSec := MaxLongPollSec
	if rawWait := r.URL.Query().Get("wait"); rawWait != "" {
		if n, err := strconv.Atoi(rawWait); err == nil && n >= 0 {
			if n > MaxLongPollSec {
				n = MaxLongPollSec
			}
			waitSec = n
		}
	}

	s.mu.Lock()
	vm := s.vms[vmSnap.key]
	if vm == nil {
		s.mu.Unlock()
		http.Error(w, "vm not found", http.StatusNotFound)
		return
	}
	vm.textWaiters++
	vm.lastTextPoll = time.Now()
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if cur := s.vms[vmSnap.key]; cur != nil {
			if cur.textWaiters > 0 {
				cur.textWaiters--
			}
			cur.lastTextPoll = time.Now()
		}
		s.mu.Unlock()
	}()

	deadline := time.Now().Add(time.Duration(waitSec) * time.Second)
	for {
		s.mu.Lock()
		cur := s.vms[vmSnap.key]
		if cur == nil {
			s.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if len(cur.textQueue) > 0 {
			item := cur.textQueue[0]
			cur.textQueue = cur.textQueue[1:]
			cur.textActive[item.id] = item
			cur.lastSeen = time.Now()
			cur.lastTextPoll = time.Now()
			s.mu.Unlock()

			w.Header().Set("X-Input-Id", item.id)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(item.text))
			return
		}
		ch := cur.textNotify
		s.mu.Unlock()

		rem := time.Until(deadline)
		if waitSec <= 0 || rem <= 0 {
			s.touchLastSeen(vmSnap.key)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		timer := time.NewTimer(rem)
		select {
		case <-ch:
			timer.Stop()
		case <-timer.C:
			s.touchLastSeen(vmSnap.key)
			w.WriteHeader(http.StatusNoContent)
			return
		case <-r.Context().Done():
			timer.Stop()
			return
		}
	}
}

func (s *Server) handleTextInputAck(w http.ResponseWriter, r *http.Request) {
	vmSnap := s.authenticate(r)
	if vmSnap == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost && r.Method != http.MethodPut {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		http.Error(w, "missing id", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	vm := s.vms[vmSnap.key]
	var item *pendingTextInput
	if vm != nil {
		item = vm.textActive[id]
	}
	s.mu.Unlock()
	if item == nil {
		w.WriteHeader(http.StatusOK)
		return
	}
	select {
	case <-item.ackCh:
	default:
		close(item.ackCh)
	}
	// Block until host finishes QMP Command+V + settle so the guest does not
	// restore its previous clipboard before macOS reads NSPasteboard.
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-item.doneCh:
	case <-timer.C:
	case <-r.Context().Done():
	}
	w.WriteHeader(http.StatusOK)
}

func (s *Server) handleHostText(w http.ResponseWriter, r *http.Request) {
	vmSnap := s.authenticate(r)
	if vmSnap == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxTextInputBytes+1))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if len(body) == 0 || len(body) > MaxTextInputBytes || !utf8.Valid(body) {
		http.Error(w, "invalid utf-8 text", http.StatusBadRequest)
		return
	}
	s.mu.RLock()
	fn := s.onHostText
	s.mu.RUnlock()
	if fn != nil {
		fn(vmSnap.key, vmSnap.name, string(body))
	}
	w.WriteHeader(http.StatusAccepted)
}
