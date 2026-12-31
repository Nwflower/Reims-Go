package guesttools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHostBluetoothRequiresOptInAndExactBluetoothEndpoint(t *testing.T) {
	s := NewTransportServer(nil)
	s.RegisterVM(VMConfig{VMName: "enabled", Token: "token-enabled", HostBluetoothEnabled: true})
	s.RegisterVM(VMConfig{VMName: "disabled", Token: "token-disabled"})
	var action, id string
	s.SetHostBluetooth(func(_ context.Context, operation, endpoint string) ([]byte, error) {
		action, id = operation, endpoint
		return []byte(`{"status":"paired"}`), nil
	})
	route := s.dispatchDynamicRoute(hostBluetoothPath, "host-bluetooth")
	for _, tc := range []struct {
		name, method, token, body, action, id string
		status                                int
	}{
		{name: "missing token", method: "GET", status: http.StatusUnauthorized},
		{name: "other VM", method: "GET", token: "token-disabled", status: http.StatusForbidden},
		{name: "scan", method: "GET", token: "token-enabled", action: "scan", status: http.StatusOK},
		{name: "foreign endpoint", method: "POST", token: "token-enabled", body: `{"id":"USB#test"}`, status: http.StatusBadRequest},
		{name: "trailing JSON", method: "POST", token: "token-enabled", body: `{"id":"BluetoothLE#test"}{}`, status: http.StatusBadRequest},
		{name: "pair", method: "POST", token: "token-enabled", body: `{"id":"BluetoothLE#test"}`, action: "pair", id: "BluetoothLE#test", status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			action, id = "", ""
			req := httptest.NewRequest(tc.method, hostBluetoothPath, strings.NewReader(tc.body))
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			res := httptest.NewRecorder()
			route(res, req)
			if res.Code != tc.status || action != tc.action || id != tc.id {
				t.Fatalf("got status %d, operation %q, endpoint %q (%s)", res.Code, action, id, res.Body)
			}
		})
	}
}

func TestHostBluetoothProbeTimeoutReturnsGatewayTimeout(t *testing.T) {
	s := NewTransportServer(nil)
	s.RegisterVM(VMConfig{VMName: "enabled", Token: "token-enabled", HostBluetoothEnabled: true})
	s.SetHostBluetooth(func(context.Context, string, string) ([]byte, error) {
		return nil, context.DeadlineExceeded
	})
	req := httptest.NewRequest(http.MethodGet, hostBluetoothPath, nil)
	req.Header.Set("Authorization", "Bearer token-enabled")
	res := httptest.NewRecorder()
	s.dispatchDynamicRoute(hostBluetoothPath, "host-bluetooth")(res, req)
	if res.Code != http.StatusGatewayTimeout {
		t.Fatalf("got status %d (%s), want %d", res.Code, res.Body, http.StatusGatewayTimeout)
	}
}
