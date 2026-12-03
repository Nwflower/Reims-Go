package guesttools

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/hex"
	"net/http"
	"strconv"
)

const (
	fileClipboardAppliedPath   = "/v1/clipboard/files/applied"
	fileClipboardReceiptHeader = "X-Reims-Clipboard-File-Receipt"
	fileClipboardRequestHeader = "X-Reims-Clipboard-File-Request"
)

var fileClipboardRequests = base32.StdEncoding.WithPadding(base32.NoPadding)

// fileClipboardReceipt tracks only the latest offered file selection for one
// VM. The clipboard response owns the manifest and file paths.
type fileClipboardReceipt struct {
	seq     uint32
	hash    string
	request string
	applied bool
}

// fileClipboardReceiptVMLocked revalidates authentication and current policy.
// The caller holds s.mu.
func (s *Server) fileClipboardReceiptVMLocked(vm *registeredVM, seq uint32) *registeredVM {
	cur := s.vms[vm.key]
	if cur == nil || cur.regGen != vm.regGen || cur.token != vm.token ||
		!s.effectiveClipboardPolicyLocked(vm.key).allowsHostToGuestFiles() || s.clip.SequenceNumber() != seq {
		return nil
	}
	return cur
}

func (s *Server) offerFileClipboardReceipt(vm *registeredVM, seq uint32, hash string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.fileClipboardReceiptVMLocked(vm, seq)
	if cur == nil {
		return ""
	}
	receipt := &cur.fileClipboardReceipt
	if receipt.request == "" || receipt.seq != seq || receipt.hash != hash {
		var nonce [16]byte
		rand.Read(nonce[:])
		*receipt = fileClipboardReceipt{seq: seq, hash: hash, request: fileClipboardRequests.EncodeToString(nonce[:])}
	}
	return receipt.request
}

func (s *Server) handleFileClipboardApplied(w http.ResponseWriter, r *http.Request) {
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
	hash := r.Header.Get("X-Clip-Hash")
	request := r.Header.Get(fileClipboardRequestHeader)
	if seqErr != nil || len(hash) != 64 || len(request) != 26 || r.ContentLength != 0 {
		http.Error(w, "invalid file clipboard receipt", http.StatusBadRequest)
		return
	}
	_, hashErr := hex.DecodeString(hash)
	_, requestErr := fileClipboardRequests.DecodeString(request)
	if hashErr != nil || requestErr != nil {
		http.Error(w, "invalid file clipboard receipt", http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	cur := s.fileClipboardReceiptVMLocked(vm, uint32(seq))
	accepted := false
	if cur != nil {
		receipt := &cur.fileClipboardReceipt
		accepted = receipt.seq == uint32(seq) && receipt.hash == hash && receipt.request == request
		if accepted && !receipt.applied {
			receipt.applied = true
			s.clipFilesApplied.Add(1)
		}
	}
	s.mu.Unlock()
	if !accepted {
		http.Error(w, "file clipboard receipt expired", http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
