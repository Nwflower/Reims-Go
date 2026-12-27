package netuplink

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin/uplink"
	"github.com/Nwflower/reims-go/internal/qmp"
)

// fakeQMP answers every command and records set_link values.
type fakeQMP struct {
	mu    sync.Mutex
	links []bool
}

func newFakeQMP(t *testing.T, path string) *fakeQMP {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	f := &fakeQMP{}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(conn)
		}
	}()
	return f
}

func (f *fakeQMP) serve(conn net.Conn) {
	defer conn.Close()
	fmt.Fprintln(conn, `{"QMP":{"version":{},"capabilities":[]}}`)
	in := bufio.NewScanner(conn)
	for in.Scan() {
		var cmd struct {
			Execute   string `json:"execute"`
			Arguments struct {
				Up bool `json:"up"`
			} `json:"arguments"`
			ID any `json:"id"`
		}
		if json.Unmarshal(in.Bytes(), &cmd) != nil {
			return
		}
		if cmd.Execute == "set_link" {
			f.mu.Lock()
			f.links = append(f.links, cmd.Arguments.Up)
			f.mu.Unlock()
		}
		reply, _ := json.Marshal(map[string]any{"return": map[string]any{}, "id": cmd.ID})
		fmt.Fprintln(conn, string(reply))
	}
}

func (f *fakeQMP) history() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.links)
}

type fakeGuest struct {
	mu       sync.Mutex
	provider string
	held     bool
	socket   string
	qmp      string
	records  []string
}

func (g *fakeGuest) Recorded(context.Context, string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.provider
}
func (g *fakeGuest) Running(context.Context) ([]string, error) { return []string{"Lab"}, nil }
func (g *fakeGuest) Channel(context.Context, string) (string, string, string, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.provider, g.socket, "52:54:00:12:34:56", g.held, nil
}
func (g *fakeGuest) Link(context.Context, string) (qmp.SocketLocation, string, error) {
	return qmp.SocketLocation{Reported: g.qmp}, "reimsbridge0", nil
}
func (g *fakeGuest) Record(_ context.Context, _, provider string, held bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.provider, g.held = provider, held
	g.records = append(g.records, fmt.Sprintf("%s held=%v", provider, held))
	return nil
}

type serviceRig struct {
	s         Service
	guest     *fakeGuest
	qmp       *fakeQMP
	old, next *fakeUplink
	logs      []string
}

func newServiceRig(t *testing.T) *serviceRig {
	t.Helper()
	dir := socketDir(t)
	r := &serviceRig{guest: &fakeGuest{provider: oldRef, socket: filepath.Join(dir, "uplink.sock"), qmp: filepath.Join(dir, "q.sock")}}
	r.qmp = newFakeQMP(t, r.guest.qmp)
	r.old, r.next = newUplink(t, "old", nil), newUplink(t, "new", nil)
	set := &uplink.Set{}
	title := i18n.LocalizedText{EnUS: "Proxy", ZhCN: "代理"}
	set.AddNetworkProvider("old.plugin", uplink.Contribution{ID: "x", Title: title}, r.old)
	set.AddNetworkProvider("new.plugin", uplink.Contribution{ID: "x", Title: title}, r.next)
	r.s = Service{C: &Controller{LinkDown: time.Millisecond}, Guest: r.guest, Providers: set,
		Locale: func() i18n.Locale { return i18n.EnUS },
		Log:    func(_, line string) { r.logs = append(r.logs, line) },
	}
	return r
}

func TestServiceStartClearsAHoldOnlyOnAColdStart(t *testing.T) {
	for _, resume := range []bool{false, true} {
		r := newServiceRig(t)
		vm := VM{Name: "Lab", Provider: oldRef, Socket: r.guest.socket, Held: true}
		if err := r.s.AttachForStart(t.Context(), vm, resume); err != nil {
			t.Fatal(err)
		}
		want := []string{oldRef + " held=false"}
		if resume {
			want = nil
		}
		if !slices.Equal(r.guest.records, want) {
			t.Fatalf("resume=%v records = %v", resume, r.guest.records)
		}
	}
}

func TestServiceSwitchRecordsAndRestoresThroughTheGuest(t *testing.T) {
	r := newServiceRig(t)
	if err := r.s.AttachForStart(t.Context(), VM{Name: "Lab", Provider: oldRef, Socket: r.guest.socket}, false); err != nil {
		t.Fatal(err)
	}
	if err := r.s.SwitchRunning(t.Context(), "Lab", newRef); err != nil {
		t.Fatal(err)
	}
	if r.guest.provider != newRef || !slices.Equal(r.qmp.history(), []bool{false, true}) {
		t.Fatalf("record=%s links=%v", r.guest.provider, r.qmp.history())
	}
	r.old.attachErr = errors.New("unreachable")
	if err := r.s.SwitchRunning(t.Context(), "Lab", oldRef); code(err) != "E_NETWORK_PROVIDER_HELD" {
		t.Fatalf("error = %v", err)
	}
	if r.guest.provider != newRef || !r.guest.held || r.old.serving()+r.next.serving() != 0 {
		t.Fatalf("record=%s held=%v", r.guest.provider, r.guest.held)
	}
	status := r.s.Describe("Lab", r.guest.provider, false, r.guest.held, true)
	if code(status.Problem) != "E_NETWORK_PROVIDER_HELD" || status.Title != "Proxy" {
		t.Fatalf("status = %+v", status)
	}
}

func TestServiceRefusesToSwitchAVMWithoutAProviderRecord(t *testing.T) {
	r := newServiceRig(t)
	r.guest.provider = ""
	if err := r.s.SwitchRunning(t.Context(), "Lab", newRef); code(err) != "E_NETWORK_PACKET_PENDING" || len(r.qmp.history()) != 0 {
		t.Fatalf("error = %v, links = %v", err, r.qmp.history())
	}
}

func TestServiceSyncAttachesRunningVMsAndSkipsHeldOnes(t *testing.T) {
	r := newServiceRig(t)
	if r.s.Sync(t.Context()) || !r.s.C.Served("Lab", oldRef) {
		t.Fatal("sync must attach the running VM")
	}
	held := newServiceRig(t)
	held.guest.held = true
	if held.s.Sync(t.Context()) || held.old.serving() != 0 || len(held.qmp.history()) != 0 {
		t.Fatal("sync must leave a held VM offline")
	}
}

func TestServiceDescribeAndTitle(t *testing.T) {
	r := newServiceRig(t)
	if got := r.s.Title(newRef); got != "Proxy" {
		t.Fatalf("title = %q", got)
	}
	if got := r.s.Title("gone.plugin/x"); got != "gone.plugin/x" {
		t.Fatalf("title = %q", got)
	}
	running := r.s.Describe("Lab", oldRef, false, false, true)
	if running.Problem != nil || !running.NotServing || len(running.Providers) != 2 {
		t.Fatalf("running = %+v", running)
	}
	if s := r.s.Describe("Lab", oldRef, true, false, false); code(s.Problem) != "E_NETWORK_PROVIDER_CONFLICT" {
		t.Fatalf("conflict = %v", s.Problem)
	}
	if s := r.s.Describe("Lab", "gone.plugin/x", false, false, false); code(s.Problem) != "E_NETWORK_PROVIDER_UNAVAILABLE" {
		t.Fatalf("missing = %v", s.Problem)
	}
	if s := r.s.Describe("Lab", "", false, false, true); s.Problem != nil || s.NotServing || s.Providers == nil {
		t.Fatalf("nat = %+v", s)
	}
}
