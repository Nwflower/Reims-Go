package guesttools

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
)

func dnsTestQuery(t *testing.T, name string, qtype uint16) []byte {
	t.Helper()
	wire, err := encodeDNSName(name)
	if err != nil {
		t.Fatal(err)
	}
	q := dnsQuestion{id: 0xabcd, flags: dnsRD, class: dnsIN, qtype: qtype, wireName: wire}
	return q.message(q.flags, nil)
}

func TestParseDNSQuery(t *testing.T) {
	raw := dnsTestQuery(t, "www.Example.com", dnsAAAA)
	got, err := parseDNSQuery(raw)
	if err != nil || got.id != 0xabcd || got.flags != dnsRD || got.name != "www.Example.com." ||
		got.qtype != dnsAAAA || got.class != dnsIN {
		t.Fatalf("parseDNSQuery = %+v, %v", got, err)
	}
	compressed := append(slices.Clone(raw), 0xc0, 0x0c, 0, dnsA, 0, dnsIN, 0, 0, 0, 0, 0, 4, 192, 0, 2, 1)
	compressed[11] = 1
	if _, err := parseDNSQuery(compressed); err != nil {
		t.Fatalf("valid compression: %v", err)
	}
	loop := slices.Clone(compressed)
	loop[len(raw)+1] = byte(len(raw))
	labelLoop := append(slices.Clone(raw[:12]), 1, 'a', 0xc0, 0x0c, 0, 1, 0, 1)
	longName := slices.Clone(raw[:12])
	for range 4 {
		longName = append(longName, 63)
		longName = append(longName, bytes.Repeat([]byte{'a'}, 63)...)
	}
	longName = append(longName, 0, 0, 1, 0, 1)
	for name, msg := range map[string][]byte{
		"self-pointer": loop, "label-cycle": labelLoop, "truncated question": raw[:len(raw)-1],
		"truncated record": compressed[:len(compressed)-1], "too large": make([]byte, maxDNSQuery+1),
		"long name": longName, "trailing data": append(slices.Clone(raw), 0),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseDNSQuery(msg); err == nil {
				t.Fatal("expected query to be rejected")
			}
		})
	}
}

type localDNSResolver struct{}

func (localDNSResolver) LookupIP(_ context.Context, network, name string) ([]net.IP, error) {
	switch {
	case name == "missing.example.", name == "v4only.example." && network == "ip6",
		name == "v6only.example." && network == "ip4":
		return nil, &net.DNSError{IsNotFound: true}
	case name == "unavailable.example.":
		return nil, &net.DNSError{IsTemporary: true}
	case network == "ip4":
		return []net.IP{net.ParseIP("192.0.2.10")}, nil
	case network == "ip6":
		return []net.IP{net.ParseIP("2001:db8::10")}, nil
	default:
		return nil, errors.New("unexpected IP network")
	}
}

func (localDNSResolver) LookupCNAME(_ context.Context, name string) (string, error) {
	if name == "v4only.example." {
		return "V4Only.example", nil
	}
	return "target.example.", nil
}
func (localDNSResolver) LookupNS(context.Context, string) ([]*net.NS, error) {
	return []*net.NS{{Host: "target.example."}}, nil
}
func (localDNSResolver) LookupAddr(_ context.Context, addr string) ([]string, error) {
	if addr != "192.0.2.10" && addr != "2001:db8::10" {
		return nil, fmt.Errorf("unexpected reverse address %s", addr)
	}
	return []string{"target.example."}, nil
}
func (localDNSResolver) LookupMX(context.Context, string) ([]*net.MX, error) {
	return []*net.MX{{Host: "target.example.", Pref: 20}}, nil
}
func (localDNSResolver) LookupTXT(context.Context, string) ([]string, error) {
	return []string{"hello", strings.Repeat("x", 256)}, nil
}
func (localDNSResolver) LookupSRV(_ context.Context, service, proto, name string) (string, []*net.SRV, error) {
	if service != "" || proto != "" || name != "_service._tcp.example." {
		return "", nil, errors.New("unexpected SRV resolver arguments")
	}
	return name, []*net.SRV{{Target: "target.example.", Port: 443, Priority: 5, Weight: 10}}, nil
}

func TestHostDNSSystemRecords(t *testing.T) {
	d := hostDNS{resolver: localDNSResolver{}}
	cfg := HostDNSConfig{}.WithDefaults()
	target := []byte("\x06target\x07example\x00")
	for _, tc := range []struct {
		qtype uint16
		name  string
		rcode uint16
		want  [][]byte
	}{
		{dnsA, "example.", 0, [][]byte{{192, 0, 2, 10}}},
		{dnsAAAA, "example.", 0, [][]byte{net.ParseIP("2001:db8::10")}},
		{dnsAAAA, "v4only.example.", 0, nil},
		{dnsA, "v6only.example.", 0, nil},
		{dnsA, "missing.example.", dnsNXDOMAIN, nil},
		{dnsAAAA, "missing.example.", dnsNXDOMAIN, nil},
		{dnsCNAME, "v4only.example.", 0, nil},
		{dnsCNAME, "alias.example.", 0, [][]byte{target}},
		{dnsNS, "example.", 0, [][]byte{target}},
		{dnsPTR, "10.2.0.192.in-addr.arpa.", 0, [][]byte{target}},
		{dnsPTR, "0.1.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.8.b.d.0.1.0.0.2.ip6.arpa.", 0, [][]byte{target}},
		{dnsMX, "example.", 0, [][]byte{append([]byte{0, 20}, target...)}},
		{dnsTXT, "example.", 0, [][]byte{[]byte("\x05hello"), []byte("\xff" + strings.Repeat("x", 255) + "\x01x")}},
		{dnsSRV, "_service._tcp.example.", 0, [][]byte{append([]byte{0, 5, 0, 10, 1, 187}, target...)}},
	} {
		t.Run(fmt.Sprintf("%d/%s", tc.qtype, tc.name), func(t *testing.T) {
			raw := dnsTestQuery(t, tc.name, tc.qtype)
			q, _ := parseDNSQuery(raw)
			reply, err := d.resolve(t.Context(), cfg, raw, q)
			if err != nil {
				t.Fatal(err)
			}
			got, answers, err := readDNSMessage(reply)
			if err != nil || got.id != q.id || got.name != q.name || got.qtype != q.qtype ||
				got.flags != dnsQR|dnsRD|dnsRA|tc.rcode || len(answers) != len(tc.want) {
				t.Fatalf("reply = %+v, answers = %+v, err = %v", got, answers, err)
			}
			for i, record := range answers {
				if record.rrtype != q.qtype || record.class != dnsIN || !bytes.Equal(record.name, q.wireName) ||
					!bytes.Equal(record.data, tc.want[i]) {
					t.Fatalf("answer %d = %+v, want data %x", i, record, tc.want[i])
				}
			}
		})
	}
	result, err := d.test(t.Context(), cfg, "example.")
	if err != nil || !slices.Equal(result.Addresses, []string{"192.0.2.10", "2001:db8::10"}) {
		t.Fatalf("system test result = %+v, %v", result, err)
	}
}

func TestHostDNSRejectsInvalidDiskConfig(t *testing.T) {
	for _, tc := range []struct{ name, json string }{
		{"http", `{"host_dns_mode":"doh","host_dns_doh_url":"http://resolver.example.test/dns-query"}`},
		{"mode", `{"host_dns_mode":"invalid","host_dns_doh_url":"https://resolver.example.test/dns-query"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "reims-go.json")
			if err := os.WriteFile(path, []byte(tc.json), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			srv := NewTransportServer(nil)
			bad := HostDNSConfig{Mode: cfg.HostDNSMode, DoHURL: cfg.HostDNSDoHURL}
			srv.SetHostDNSConfig(bad)
			if got := srv.hostDNSConfig; got != (HostDNSConfig{}).WithDefaults() {
				t.Fatalf("bridge config = %+v, expected safe defaults", got)
			}
			raw := dnsTestQuery(t, "example.org.", 65)
			q, _ := parseDNSQuery(raw)
			if _, err := (hostDNS{}).resolve(t.Context(), bad, raw, q); err == nil {
				t.Fatal("resolver accepted invalid configuration")
			}
		})
	}
}

func TestHostDNSDoH(t *testing.T) {
	raw := dnsTestQuery(t, "example.org.", 65)
	q, _ := parseDNSQuery(raw)
	reply := q.response(dnsNXDOMAIN, nil)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Accept") != dnsMediaType || r.Header.Get("Content-Type") != dnsMediaType {
			t.Error("unexpected DoH method or headers")
		}
		request, err := io.ReadAll(r.Body)
		if r.URL.Path == "/probe" {
			query, parseErr := parseDNSQuery(request)
			if err != nil || parseErr != nil || query.name != "example.com." {
				t.Errorf("invalid DoH test query: %x, %v, %v", request, err, parseErr)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", dnsMediaType)
			switch query.qtype {
			case dnsA:
				msg := query.response(0, nil)
				addRecord := func(owner []byte, rrtype uint16, data []byte) {
					msg = append(msg, owner...)
					msg = binary.BigEndian.AppendUint16(msg, rrtype)
					msg = binary.BigEndian.AppendUint16(msg, dnsIN)
					msg = binary.BigEndian.AppendUint32(msg, 0)
					msg = binary.BigEndian.AppendUint16(msg, uint16(len(data)))
					msg = append(msg, data...)
				}
				owner := []byte{0xc0, dnsHeaderSize}
				target, _ := encodeDNSName("alias.example.com.")
				unrelated, _ := encodeDNSName("other.example.com.")
				addRecord(unrelated, dnsA, []byte{192, 0, 2, 20})
				addRecord(owner, dnsAAAA, net.ParseIP("2001:db8::20"))
				addRecord(target, dnsA, []byte{192, 0, 2, 10})
				addRecord(owner, dnsCNAME, append([]byte("\x05alias"), owner...))
				binary.BigEndian.PutUint16(msg[6:], 4)
				_, _ = w.Write(msg)
			case dnsAAAA:
				_, _ = w.Write(query.response(0, [][]byte{net.ParseIP("2001:db8::10")}))
			default:
				t.Errorf("unexpected DoH test query type %d", query.qtype)
			}
			return
		}
		if err != nil || !bytes.Equal(request, raw) {
			t.Errorf("unexpected DoH body: %x, %v", request, err)
		}
		if r.URL.Path == "/status" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", dnsMediaType)
		switch r.URL.Path {
		case "/type":
			w.Header().Set("Content-Type", "text/plain")
		case "/large":
			_, _ = w.Write(make([]byte, maxDNSResponse+1))
			return
		case "/mismatch":
			bad := slices.Clone(reply)
			bad[0] ^= 1
			_, _ = w.Write(bad)
			return
		}
		_, _ = w.Write(reply)
	}))
	defer srv.Close()
	d := hostDNS{client: srv.Client()}
	for _, mode := range []string{"doh", "system"} {
		got, err := d.resolve(t.Context(), HostDNSConfig{Mode: mode, DoHURL: srv.URL}, raw, q)
		if err != nil || !bytes.Equal(got, reply) {
			t.Fatalf("%s DoH reply = %x, %v", mode, got, err)
		}
	}
	for _, tc := range []struct{ path, want string }{
		{"/status", "HTTP 502"}, {"/type", "content type"}, {"/large", "exceeds"}, {"/mismatch", "invalid DNS response"},
	} {
		_, err := d.resolve(t.Context(), HostDNSConfig{Mode: "doh", DoHURL: srv.URL + tc.path}, raw, q)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: unexpected upstream error: %v", tc.path, err)
		}
	}
	result, err := d.test(t.Context(), HostDNSConfig{Mode: "doh", DoHURL: srv.URL + "/probe"}, "example.com")
	if err != nil || !slices.Equal(result.Addresses, []string{"192.0.2.10", "2001:db8::10"}) {
		t.Fatalf("DoH test result = %+v, %v", result, err)
	}
}

func TestGuestToolsDNSRouteAndStatus(t *testing.T) {
	srv := NewTransportServer(nil)
	srv.hostDNS.resolver = localDNSResolver{}
	port, err := srv.Start(-1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close(context.Background()) })
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	vm := VMConfig{VMName: "dns-test", Token: "dns-token", SharedDir: t.TempDir()}
	srv.RegisterVM(vm)
	request := func(method, path, auth string, body []byte, wantStatus int) ([]byte, http.Header) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, baseURL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", auth)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		got, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != wantStatus {
			t.Fatalf("%s: HTTP %d, want %d. Body %q, err %v", path, resp.StatusCode, wantStatus, got, err)
		}
		return got, resp.Header
	}
	raw := dnsTestQuery(t, "example.org.", dnsA)
	const dnsPath = "/v1/dns-query"
	const bearer = "Bearer dns-token"
	request(http.MethodPost, dnsPath, "", raw, 401)
	request(http.MethodPost, dnsPath, "Bearer wrong", raw, 401)
	request(http.MethodPost, dnsPath, "Basic cmVpbXM6ZG5zLXRva2Vu", raw, 401)
	request(http.MethodPost, dnsPath, bearer, raw, 403)
	for _, enabled := range []bool{false, true} {
		vm.HostDNSEnabled = enabled
		srv.RegisterVM(vm)
		got, _ := request(http.MethodGet, "/v1/config", bearer, nil, 200)
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(got, &fields); err != nil {
			t.Fatal(err)
		}
		var actual bool
		if err := json.Unmarshal(fields["host_dns_enabled"], &actual); err != nil || actual != enabled {
			t.Fatalf("/v1/config: %s, %v", got, err)
		}
	}
	request(http.MethodGet, dnsPath, bearer, nil, 405)
	request(http.MethodPost, dnsPath, bearer, make([]byte, maxDNSQuery+1), 400)
	for _, tc := range []struct {
		name         string
		opcode, code uint16
	}{
		{"example.org.", 0, 0},
		{"missing.example.", 0, dnsNXDOMAIN},
		{"unavailable.example.", 0, dnsSERVFAIL},
		{"example.org.", 2 << 11, dnsNOTIMP},
	} {
		wire := dnsTestQuery(t, tc.name, dnsA)
		binary.BigEndian.PutUint16(wire[2:], tc.opcode|dnsRD)
		got, header := request(http.MethodPost, dnsPath, bearer, wire, 200)
		reply, records, err := readDNSMessage(got)
		if err != nil || header.Get("Content-Type") != dnsMediaType ||
			reply.flags != dnsQR|dnsRD|dnsRA|tc.opcode|tc.code {
			t.Fatalf("%s: invalid DNS reply = %+v, headers %v, error %v", tc.name, reply, header, err)
		}
		if tc.code == 0 && (len(records) != 1 || !bytes.Equal(records[0].data, []byte{192, 0, 2, 10})) {
			t.Fatalf("unexpected answer: %+v", records)
		}
	}
	request(http.MethodPost, "/v1/status", bearer, []byte("{\"host_dns_active\":true,\"host_dns_config_stale\":true}"), 200)
	if status := srv.Status(vm.VMName, time.Minute); !status.HostDNSEnabled || !status.HostDNSReported || !status.HostDNSActive || !status.HostDNSConfigStale {
		t.Fatalf("unexpected live status: %+v", status)
	}
	request(http.MethodPost, "/v1/status", bearer, []byte("{\"host_dns_active\":false}"), 200)
	if status := srv.Status(vm.VMName, time.Minute); !status.HostDNSReported || status.HostDNSActive || status.HostDNSConfigStale {
		t.Fatalf("unexpected cleared status: %+v", status)
	}
	request(http.MethodPost, "/v1/status", bearer, []byte(`{"agent_version":2}`), 200)
	if status := srv.Status(vm.VMName, time.Minute); !status.Connected || status.HostDNSReported {
		t.Fatalf("legacy status was treated as a DNS report: %+v", status)
	}
	request(http.MethodPost, "/v1/status", bearer, []byte(`{"host_dns_active":true}`), 200)
	srv.mu.Lock()
	srv.vms[vmRegistryKey(vm.DriverID, vm.VMName)].lastStatus = time.Now().Add(-2 * time.Minute)
	srv.mu.Unlock()
	if status := srv.Status(vm.VMName, time.Minute); !status.Connected || status.HostDNSReported || status.HostDNSActive {
		t.Fatalf("expired status was treated as a live DNS report: %+v", status)
	}
}

func TestGuestDNSScriptCommands(t *testing.T) {
	for _, tc := range []struct {
		script []byte
		want   []string
	}{
		{guestDNSProxy, []string{"IO::Socket::INET", "IO::Select", "LocalPort => 53, Proto => 'udp'", "LocalPort => 53, Proto => 'tcp'", "POST /v1/dns-query HTTP/1.0", "Authorization: Bearer", "pack('n', length($reply))", "SIG{PIPE}", "alarm 7", "reload_config"}},
		{guestApplyHostDNS, []string{"chmod 600", "launchctl bootstrap system", "RunAtLoad", "KeepAlive", "networksetup -getdnsservers \"$svc\"", "networksetup -setdnsservers \"$svc\" 127.0.0.1", "dig @127.0.0.1"}},
		{guestDisableHostDNS, []string{"launchctl bootout", "networksetup -setdnsservers \"$svc\" Empty"}},
		{GuestAgentScript(), []string{"host_dns_active", "host_dns_config_stale", "launchctl print system/com.reimsgo.dns-proxy"}},
		{GuestUninstallScript(), []string{"Disable-Host-DNS.command"}},
	} {
		for _, want := range tc.want {
			if !bytes.Contains(tc.script, []byte(want)) {
				t.Errorf("guest scripts missing %q", want)
			}
		}
	}
}
