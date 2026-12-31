package guesttools

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
)

const hostBluetoothPath = "/v1/host-bluetooth"

// ErrHostBluetoothUnavailable means the active host runtime lacks the Bluetooth API.
var ErrHostBluetoothUnavailable = errors.New("Windows Bluetooth runtime unavailable")

// SetHostBluetooth installs the host implementation where the platform provides one.
func (s *Server) SetHostBluetooth(run func(context.Context, string, string) ([]byte, error)) {
	var operation sync.Mutex
	s.mu.Lock()
	s.dynamicRoutes[hostBluetoothPath] = func(w http.ResponseWriter, r *http.Request) {
		s.handleHostBluetooth(w, r, run, &operation)
	}
	s.mu.Unlock()
}

func (s *Server) handleHostBluetooth(w http.ResponseWriter, r *http.Request, run func(context.Context, string, string) ([]byte, error), operation *sync.Mutex) {
	vm := s.authenticateToken(bearerToken(r))
	if vm == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	action, id, timeout := "scan", "", 45*time.Second
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		var request struct {
			ID string `json:"id"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF || !validBluetoothID(request.ID) {
			http.Error(w, "expected a Bluetooth endpoint ID from scan", http.StatusBadRequest)
			return
		}
		action, id, timeout = "pair", request.ID, 90*time.Second
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	current := s.vms[vm.key]
	enabled := current != nil && current.regGen == vm.regGen && current.hostBluetoothEnabled
	acquired := enabled && operation.TryLock()
	s.mu.RUnlock()
	if !enabled {
		http.Error(w, "host Bluetooth is disabled for this VM", http.StatusForbidden)
		return
	}
	if !acquired {
		http.Error(w, "host Bluetooth is busy", http.StatusConflict)
		return
	}
	defer operation.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	result, err := run(ctx, action, id)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		http.Error(w, "host Bluetooth operation timed out", http.StatusGatewayTimeout)
	case errors.Is(err, ErrHostBluetoothUnavailable):
		http.Error(w, ErrHostBluetoothUnavailable.Error(), http.StatusNotImplemented)
	case err != nil || !json.Valid(result):
		http.Error(w, "Windows Bluetooth operation failed", http.StatusBadGateway)
	default:
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(result)
	}
}

func validBluetoothID(id string) bool {
	protocol, endpoint, ok := strings.Cut(id, "#")
	return ok && endpoint != "" && len(id) <= 1024 &&
		(strings.EqualFold(protocol, "Bluetooth") || strings.EqualFold(protocol, "BluetoothLE")) &&
		strings.IndexFunc(id, unicode.IsControl) == -1
}
