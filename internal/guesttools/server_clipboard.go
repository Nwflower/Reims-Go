package guesttools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

func (s *Server) watchClipboardLoop(ctx context.Context) {
	defer s.watcherCount.Add(-1)
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	pruneTicker := time.NewTicker(time.Minute)
	defer pruneTicker.Stop()
	lastSeq := s.clip.SequenceNumber()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-pruneTicker.C:
			s.pruneExpiredClipStaging(now)
		case <-ticker.C:
			seq := s.clip.SequenceNumber()
			if seq != lastSeq {
				lastSeq = seq
				s.broadcastClipChange()
			}
		}
	}
}

func (s *Server) clipNotifyChan() <-chan struct{} {
	s.mu.RLock()
	ch := s.clipNotify
	s.mu.RUnlock()
	return ch
}

func (s *Server) broadcastClipChange() {
	s.mu.Lock()
	old := s.clipNotify
	s.clipNotify = make(chan struct{})
	s.mu.Unlock()
	if old != nil {
		close(old)
	}
}

// NotifyClipboardChanged explicitly wakes any pending long-poll clipboard waiters.
func (s *Server) NotifyClipboardChanged() {
	s.broadcastClipChange()
}

func textHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func payloadHash(p ClipPayload) string {
	switch p.Kind {
	case ClipPNG:
		h := sha256.New()
		h.Write([]byte("png:"))
		h.Write(p.Data)
		return hex.EncodeToString(h.Sum(nil))
	case ClipText:
		return textHash(string(p.Data))
	default:
		return textHash("")
	}
}

func (s *Server) readClipboardState(wantImage, wantFiles bool) (ClipPayload, uint32, error) {
	if clip, ok := s.clip.(interface {
		readClipboard(bool, bool) (ClipPayload, uint32, error)
	}); ok {
		return clip.readClipboard(wantImage, wantFiles)
	}
	// A clipboard without atomic snapshots can return a newer payload with
	// this sequence, which is safe for a subsequent conditional write.
	seq := s.clip.SequenceNumber()
	payload, err := s.clip.Read()
	return payload, seq, err
}

func (s *Server) readClipboardForSync(wantImage, wantFiles bool) (ClipPayload, uint32, string, error) {
	if clip, ok := s.clip.(interface {
		// The returned data is immutable and can be passed to io.Writer.
		// For files, the cached hash describes the companion, if present.
		readClipboardForSync(bool, bool) (ClipPayload, uint32, string, error)
	}); ok {
		return clip.readClipboardForSync(wantImage, wantFiles)
	}
	payload, seq, err := s.readClipboardState(wantImage, wantFiles)
	return payload, seq, "", err
}

func setClipboardSeq(w http.ResponseWriter, seq uint32) {
	w.Header().Set("X-Clip-Seq", strconv.FormatUint(uint64(seq), 10))
}

func (s *Server) handleClipboard(w http.ResponseWriter, r *http.Request) {
	vm := s.authenticate(r)
	if vm == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodGet:
		if r.URL.Query().Get("format") == "tar" {
			s.serveClipboardArchive(w, r, vm)
			return
		}
		s.getClipboard(w, r, vm)
	case http.MethodPost, http.MethodPut:
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if mediaType == "application/x-tar" {
			if err != nil {
				http.Error(w, "invalid clipboard content type", http.StatusBadRequest)
				return
			}
			s.postClipboardFiles(w, r, vm, s.EffectiveClipboardPolicy(vm.key))
			return
		}
		s.postClipboard(w, r, vm.key)
	default:
		if !s.EffectiveClipboardPolicy(vm.key).Enabled {
			writeFeatureDisabled(w, "clipboard")
			return
		}
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func acceptsClipFormat(raw, want string) bool {
	for _, part := range strings.Split(raw, ",") {
		if strings.EqualFold(strings.TrimSpace(part), want) {
			return true
		}
	}
	return false
}

func prepareClipboardFiles(rawPaths []string) []DropShareEntry {
	if len(rawPaths) > MaxClipboardFiles {
		return nil
	}
	used := make(map[string]bool)
	var entries []DropShareEntry
	for _, raw := range rawPaths {
		if raw == "" || strings.ContainsRune(raw, '\x00') ||
			strings.HasPrefix(strings.ReplaceAll(raw, "\\", "/"), "//") || !filepath.IsAbs(raw) {
			continue
		}
		clean := filepath.Clean(raw)
		st, err := statDropPath(clean, true)
		if err != nil {
			continue
		}
		base := filepath.Base(clean)
		if !filepath.IsLocal(base) || base == "." || base == ".." ||
			strings.ContainsAny(base, "/\\\x00:<>|\"?*\r\n") || strings.IndexFunc(base, unicode.IsControl) >= 0 {
			continue
		}
		ext := ""
		if !st.IsDir() {
			ext = filepath.Ext(base)
		}
		alias := base
		for i := 1; used[strings.ToLower(alias)]; i++ {
			alias = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(base, ext), i, ext)
		}
		used[strings.ToLower(alias)] = true
		entries = append(entries, DropShareEntry{Name: alias, HostPath: clean, IsDir: st.IsDir()})
	}
	return entries
}

func (s *Server) clipboardFileManifest(vmKey string, seq uint32, entries []DropShareEntry) (ClipPayload, string) {
	// A new copy needs a fresh WebDAV URL even if the guest last synced the
	// same paths. On-disk edits alone must leave the clipboard untouched.
	h := sha256.New()
	fmt.Fprintf(h, "files:%d\x00", seq)
	items := make([]string, len(entries))
	for i, entry := range entries {
		items[i] = entry.Name
		fmt.Fprintf(h, "%s\x00%s\x00", entry.HostPath, entry.Name)
	}
	hash := hex.EncodeToString(h.Sum(nil))
	dropID := "clip-" + hash[:16]
	if !s.ensureClipboardShare(vmKey, dropID, entries) {
		return ClipPayload{}, ""
	}
	body, _ := json.Marshal(struct {
		DropID string   `json:"drop_id"`
		Items  []string `json:"items"`
	}{dropID, items})
	return ClipPayload{Kind: ClipFiles, Data: body}, hash
}

func (s *Server) clipboardForGuest(vmKey string, payload ClipPayload, seq uint32, hash string, wantFiles, wantImage bool, maxImageBytes int) (ClipPayload, string) {
	if payload.Kind == ClipFiles {
		if wantFiles && !s.isStagedClipboardFiles(payload.Files) {
			if entries := prepareClipboardFiles(payload.Files); len(entries) > 0 {
				return s.clipboardFileManifest(vmKey, seq, entries)
			}
		}
		if payload.companion == nil {
			return ClipPayload{}, ""
		}
		payload = *payload.companion
	}
	if payload.Kind == ClipText || (payload.Kind == ClipPNG && wantImage && len(payload.Data) <= maxImageBytes) {
		if hash == "" {
			hash = payloadHash(payload)
		}
		return payload, hash
	}
	return ClipPayload{}, ""
}

func (s *Server) getClipboard(w http.ResponseWriter, r *http.Request, vm *registeredVM) {
	vmKey := vm.key
	waitSec, err := strconv.Atoi(r.URL.Query().Get("wait"))
	if err != nil {
		waitSec = 0
	}
	wait := time.Duration(max(0, min(waitSec, MaxLongPollSec))) * time.Second
	ackCapable := r.Header.Get(clipboardAckHeader) == "1"
	start := time.Now()
	wantsImage := acceptsClipFormat(r.URL.Query().Get("accept"), "image") ||
		strings.Contains(strings.ToLower(r.Header.Get("Accept")), "image/png")
	wantsFiles := acceptsClipFormat(r.URL.Query().Get("accept"), "files")
	since := r.URL.Query().Get("since")
	sinceSeq, seqErr := strconv.ParseUint(r.URL.Query().Get("since_seq"), 10, 32)
	hasSinceSeq := seqErr == nil

	for {
		ch := s.clipNotifyChan()
		deadline := start.Add(wait)
		if ackCapable && s.windowClipboardActive(vm) {
			deadline = start.Add(min(wait, 250*time.Millisecond))
		}
		policy := s.EffectiveClipboardPolicy(vmKey)
		if !policy.Enabled {
			writeFeatureDisabled(w, "clipboard")
			return
		}
		if policy.allowsHostToGuest() {
			if ov := s.takeClipOverride(vmKey); ov != nil {
				s.touchLastSeen(vmKey)
				atomic.AddUint64(&s.clipStatsH2G, 1)
				setClipboardSeq(w, s.clip.SequenceNumber())
				w.Header().Set("X-Clip-Hash", ov.hash)
				w.Header().Set("X-Clip-Kind", string(ClipText))
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				_, _ = w.Write([]byte(ov.text))
				close(ov.servedCh)
				return
			}

			wantImage := wantsImage && policy.SyncImages
			wantFiles := wantsFiles && policy.allowsHostToGuestFiles()
			payload, seq, h, err := s.readClipboardForSync(wantImage, wantFiles)
			if err != nil {
				atomic.AddUint64(&s.clipStatsErr, 1)
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			payload, h = s.clipboardForGuest(vmKey, payload, seq, h, wantFiles, wantImage, policy.MaxImageBytes)
			if h != "" {
				unchanged := since == h && (!hasSinceSeq || seq == uint32(sinceSeq))
				expired := !time.Now().Before(deadline)
				if ackCapable {
					recheck := unchanged && hasSinceSeq
					if offer := s.offerGuestClipboard(vm, seq, h, recheck, expired); offer.ticket != "" {
						w.Header().Set(clipboardAckHeader, "1")
						w.Header().Set(clipboardWindowHeader, strconv.FormatUint(offer.window, 10))
						w.Header().Set(clipboardRequestHeader, offer.ticket)
						if recheck {
							w.Header().Set(clipboardRecheckHeader, "1")
						}
						unchanged = false
					}
				}
				if !unchanged || expired {
					setClipboardSeq(w, seq)
					w.Header().Set("X-Clip-Hash", h)
					w.Header().Set("X-Clip-Kind", string(payload.Kind))
					s.touchLastSeen(vmKey)
					if unchanged {
						w.WriteHeader(http.StatusNotModified)
						return
					}
					atomic.AddUint64(&s.clipStatsH2G, 1)
					if payload.Kind == ClipFiles {
						w.Header().Set("Content-Type", "application/json")
						if r.Header.Get(fileClipboardReceiptHeader) == "1" && w.Header().Get(clipboardRecheckHeader) == "" {
							if request := s.offerFileClipboardReceipt(vm, seq, h); request != "" {
								w.Header().Set(fileClipboardRequestHeader, request)
							}
						}
					} else if payload.Kind == ClipPNG {
						w.Header().Set("Content-Type", "image/png")
					} else {
						w.Header().Set("Content-Type", "text/plain; charset=utf-8")
					}
					_, _ = w.Write(payload.Data)
					return
				}
			} else if time.Until(deadline) <= 0 {
				s.touchLastSeen(vmKey)
				setClipboardSeq(w, seq)
				w.WriteHeader(http.StatusNotModified)
				return
			}
		} else if time.Until(deadline) <= 0 {
			// Keep guest-to-host-only agents from busy-looping.
			setClipboardSeq(w, s.clip.SequenceNumber())
			w.WriteHeader(http.StatusNoContent)
			return
		}

		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-ch:
			timer.Stop()
		case <-timer.C:
			// Re-read after the timeout in case the watcher has yet to notify us.
		case <-r.Context().Done():
			timer.Stop()
			return
		}
	}
}

var errClipboardConflict = errors.New("host clipboard changed")

func (s *Server) postClipboard(w http.ResponseWriter, r *http.Request, vmName string) {
	policy := s.EffectiveClipboardPolicy(vmName)
	if !policy.Enabled {
		writeFeatureDisabled(w, "clipboard")
		return
	}
	isImage := strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "image/png")
	if policy.Direction == ClipboardHostToGuest || (isImage && !policy.SyncImages) {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	var baseSeq *uint32
	if raw := r.Header.Get("X-Clip-Base-Seq"); policy.Direction != ClipboardGuestToHost && raw != "" {
		n, err := strconv.ParseUint(raw, 10, 32)
		if err != nil {
			http.Error(w, "invalid X-Clip-Base-Seq", http.StatusBadRequest)
			return
		}
		base := uint32(n)
		baseSeq = &base
	}

	limit := MaxClipboardBytes
	if isImage {
		limit = policy.MaxImageBytes
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
	if err != nil {
		atomic.AddUint64(&s.clipStatsErr, 1)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if len(body) > limit {
		http.Error(w, "clipboard too large", http.StatusRequestEntityTooLarge)
		return
	}
	payload := ClipPayload{Kind: ClipText, Data: body}
	if isImage {
		png, ok := TrimPNG(body)
		if !ok {
			http.Error(w, "clipboard payload must be a valid PNG", http.StatusBadRequest)
			return
		}
		payload = ClipPayload{Kind: ClipPNG, Data: png}
	} else {
		if !utf8.Valid(body) {
			http.Error(w, "clipboard payload must be valid UTF-8", http.StatusBadRequest)
			return
		}
		payload.Data = []byte(strings.ReplaceAll(string(body), "\r\n", "\n"))
	}
	h := payloadHash(payload)
	seq, err := s.applyClipboardPost(payload, baseSeq)
	if errors.Is(err, errClipboardConflict) {
		setClipboardSeq(w, seq)
		http.Error(w, errClipboardConflict.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		atomic.AddUint64(&s.clipStatsErr, 1)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	setClipboardSeq(w, seq)
	w.Header().Set("X-Clip-Kind", string(payload.Kind))
	w.Header().Set("X-Clip-Hash", h)
	w.WriteHeader(http.StatusOK)
}

func (s *Server) applyClipboardPost(payload ClipPayload, baseSeq *uint32) (uint32, error) {
	s.clipWriteMu.Lock()
	defer s.clipWriteMu.Unlock()

	seq := s.clip.SequenceNumber()
	if baseSeq != nil && seq != *baseSeq {
		return seq, errClipboardConflict
	}
	current, seq, err := s.readClipboardState(true, false)
	if err == nil {
		if baseSeq != nil && seq != *baseSeq {
			return seq, errClipboardConflict
		}
		if current.Kind == payload.Kind && bytes.Equal(current.Data, payload.Data) {
			return seq, nil
		}
	}

	if clip, ok := s.clip.(interface {
		writeClipboard(ClipPayload, *uint32) (uint32, error)
	}); ok {
		seq, err = clip.writeClipboard(payload, baseSeq)
	} else {
		seq = s.clip.SequenceNumber()
		if baseSeq != nil && seq != *baseSeq {
			return seq, errClipboardConflict
		}
		if payload.Kind == ClipPNG {
			err = s.clip.WritePNG(payload.Data)
		} else {
			err = s.clip.WriteText(string(payload.Data))
		}
		seq = s.clip.SequenceNumber()
	}
	if err == nil {
		atomic.AddUint64(&s.clipStatsG2H, 1)
		s.broadcastClipChange()
	}
	return seq, err
}

func (s *Server) takeClipOverride(vmName string) *pendingClipOverride {
	s.mu.Lock()
	defer s.mu.Unlock()
	vm := s.vms[vmName]
	if vm == nil || vm.clipOverride == nil {
		return nil
	}
	ov := vm.clipOverride
	vm.clipOverride = nil
	return ov
}
