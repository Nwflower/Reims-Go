package netuplink

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin/uplink"
	"github.com/Nwflower/reims-go/internal/privsock"
	"github.com/Nwflower/reims-go/internal/testutil/socketdir"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

// fakeUplink stands in for a Sidecar. It opens real sockets in this process, so
// the controller's ownership checks run against the operating system.
type fakeUplink struct {
	mu                  sync.Mutex
	listeners           map[string]net.Listener
	calls               []string
	name                string
	log                 *[]string
	attachErr, detach   error
	silent, keepServing bool
	owner               int
}

func newUplink(t *testing.T, name string, log *[]string) *fakeUplink {
	f := &fakeUplink{listeners: map[string]net.Listener{}, name: name, log: log, owner: os.Getpid()}
	t.Cleanup(f.crash)
	return f
}

func (f *fakeUplink) note(what string) {
	f.calls = append(f.calls, what)
	if f.log != nil {
		*f.log = append(*f.log, f.name+" "+what)
	}
}

func (f *fakeUplink) Attach(_ context.Context, req pluginproto.NetworkAttachParams) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("attach")
	if f.attachErr != nil {
		return f.attachErr
	}
	if f.silent || f.listeners[req.Ref.Name] != nil {
		return nil
	}
	l, err := net.Listen("unix", req.SocketPath)
	if err != nil {
		return err
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	f.listeners[req.Ref.Name] = l
	return nil
}

func (f *fakeUplink) Detach(_ context.Context, req pluginproto.NetworkDetachParams) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.note("detach")
	if l := f.listeners[req.Ref.Name]; l != nil && !f.keepServing {
		_ = l.Close()
		delete(f.listeners, req.Ref.Name)
	}
	return f.detach
}

func (f *fakeUplink) OwnerPID() int { return f.owner }

// crash closes every listener and leaves the socket files, as a dead Sidecar.
func (f *fakeUplink) crash() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for name, l := range f.listeners {
		_ = l.Close()
		delete(f.listeners, name)
	}
}

func (f *fakeUplink) serving() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.listeners)
}

func (f *fakeUplink) registered(ref string) uplink.Registered {
	return uplink.Registered{Ref: ref, Provider: f, Contribution: uplink.Contribution{ID: "x", PluginID: strings.Split(ref, "/")[0]}}
}

// fakeLink records the guest link state; failAt makes the n-th call fail.
type fakeLink struct {
	mu     sync.Mutex
	down   bool
	calls  []bool
	failAt map[int]bool
	log    *[]string
}

func (l *fakeLink) SetLink(_ context.Context, up bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, up)
	if l.log != nil {
		*l.log = append(*l.log, fmt.Sprintf("link %v", up))
	}
	if l.failAt[len(l.calls)] {
		return errors.New("QMP timed out")
	}
	l.down = !up
	return nil
}

const (
	oldRef = "old.plugin/x"
	newRef = "new.plugin/x"
)

type rig struct {
	c         *Controller
	old, next *fakeUplink
	link      *fakeLink
	vm        VM
	log       []string
	committed string
	held      bool
}

// socketDir stays under the sun_path limit even under a long test TEMP.
func socketDir(t *testing.T) string { return socketdir.New(t) }

// newRig starts with a running VM that the old provider serves.
func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{c: &Controller{LinkDown: time.Millisecond}, committed: oldRef}
	r.old, r.next = newUplink(t, "old", &r.log), newUplink(t, "new", &r.log)
	r.link = &fakeLink{log: &r.log}
	r.vm = VM{Name: "Lab", Provider: oldRef, Socket: filepath.Join(socketDir(t), "uplink.sock"), MAC: "52:54:00:AA:BB:CC"}
	if err := r.c.Attach(t.Context(), r.vm, r.old.registered(oldRef)); err != nil {
		t.Fatal(err)
	}
	r.log = nil
	return r
}

func (r *rig) switchTo(t *testing.T, change func(*Switch)) error {
	t.Helper()
	s := Switch{VM: r.vm, Old: r.old.registered(oldRef), New: r.next.registered(newRef), Link: r.link,
		Commit: func() error { r.log = append(r.log, "commit"); r.committed = newRef; return nil },
		Hold:   func() error { r.log = append(r.log, "hold"); r.committed, r.held = oldRef, true; return nil },
	}
	if change != nil {
		change(&s)
	}
	return r.c.Switch(t.Context(), s)
}

func code(err error) string {
	var coded *i18n.CodedError
	if errors.As(err, &coded) {
		return coded.Code
	}
	return ""
}

// assertHeld checks the single state every failed switch must end in.
func (r *rig) assertHeld(t *testing.T, err error) {
	t.Helper()
	if code(err) != "E_NETWORK_PROVIDER_HELD" {
		t.Fatalf("error = %v (%s), want provider_held", err, code(err))
	}
	if r.old.serving()+r.next.serving() != 0 {
		t.Fatalf("an uplink still serves: old=%d new=%d", r.old.serving(), r.next.serving())
	}
	if !r.link.down || r.committed != oldRef || !r.held || !r.c.Held("Lab") {
		t.Fatalf("state: down=%v committed=%s held=%v", r.link.down, r.committed, r.held)
	}
	if r.c.Served("Lab", oldRef) || r.c.Served("Lab", newRef) {
		t.Fatal("a held VM must not report a serving provider")
	}
}

func TestSwitchReleasesBeforeItAttachesAndRaisesTheLinkLast(t *testing.T) {
	r := newRig(t)
	if err := r.switchTo(t, nil); err != nil {
		t.Fatal(err)
	}
	want := []string{"link false", "old detach", "new attach", "commit", "link true"}
	if !slices.Equal(r.log, want) {
		t.Fatalf("steps = %v, want %v", r.log, want)
	}
	if !r.c.Served("Lab", newRef) || r.old.serving() != 0 || r.next.serving() != 1 || r.committed != newRef {
		t.Fatal("the new provider must be the only one")
	}
}

func TestSwitchFailuresLeaveTheGuestOffline(t *testing.T) {
	boom := errors.New("boom")
	cases := map[string]struct {
		prepare func(*rig)
		change  func(*Switch)
	}{
		"link down fails":           {prepare: func(r *rig) { r.link.failAt = map[int]bool{1: true} }},
		"old detach reports error":  {prepare: func(r *rig) { r.old.detach = boom }},
		"new attach fails":          {prepare: func(r *rig) { r.next.attachErr = boom }},
		"new never listens":         {prepare: func(r *rig) { r.next.silent = true }},
		"listener of another owner": {prepare: func(r *rig) { r.next.owner = os.Getpid() + 1 }},
		"commit fails":              {change: func(s *Switch) { s.Commit = func() error { return boom } }},
		"link up fails":             {prepare: func(r *rig) { r.link.failAt = map[int]bool{2: true} }},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			if tc.prepare != nil {
				tc.prepare(r)
			}
			r.assertHeld(t, r.switchTo(t, tc.change))
		})
	}
}

func TestOldListenerThatStaysBlocksTheNewOne(t *testing.T) {
	r := newRig(t)
	r.old.keepServing = true
	err := r.switchTo(t, nil)
	// The link is down, so the guest is offline, but the old listener remains.
	if code(err) != "E_NETWORK_PROVIDER_HELD" || !r.link.down {
		t.Fatalf("error = %v, down = %v", err, r.link.down)
	}
	if r.next.serving() != 0 || slices.Contains(r.log, "new attach") {
		t.Fatalf("a second uplink was added next to the old one: %v", r.log)
	}
}

func TestOfflineThatCannotBeProvenSaysSo(t *testing.T) {
	r := newRig(t)
	r.old.keepServing = true
	r.link.failAt = map[int]bool{1: true, 2: true}
	if err := r.switchTo(t, nil); code(err) != "E_NETWORK_PROVIDER_UNCONFIRMED" {
		t.Fatalf("error = %v", err)
	}
	if r.next.serving() != 0 {
		t.Fatal("the new provider must not listen")
	}
}

func TestFailedRestoreOfTheRecordStillHoldsInMemory(t *testing.T) {
	r := newRig(t)
	r.next.attachErr = errors.New("boom")
	err := r.switchTo(t, func(s *Switch) { s.Hold = func() error { return errors.New("disk full") } })
	if code(err) != "E_NETWORK_PROVIDER_HELD" || !strings.Contains(err.Error()+fmt.Sprint(errors.Unwrap(err)), "disk full") {
		t.Fatalf("error = %v", err)
	}
	if !r.c.Held("Lab") || !r.link.down || r.old.serving() != 0 {
		t.Fatal("a failed record write must not release the hold")
	}
	// The record on disk still names the old provider without a hold, and the
	// sync must not attach it again.
	r.old.calls = nil
	settled := r.c.Restore(t.Context(), r.restore(r.vm))
	if !settled || len(r.old.calls) != 0 {
		t.Fatalf("a held VM was restored: %v", r.old.calls)
	}
}

func TestSwitchRepairsAHeldVMAndRepeats(t *testing.T) {
	r := newRig(t)
	r.next.attachErr = errors.New("upstream unreachable")
	r.assertHeld(t, r.switchTo(t, nil))
	r.next.attachErr = nil
	r.vm.Held = true
	if err := r.switchTo(t, nil); err != nil {
		t.Fatalf("repair: %v", err)
	}
	if r.c.Held("Lab") || r.link.down || !r.c.Served("Lab", newRef) {
		t.Fatal("repair must clear the hold and raise the link")
	}
	// Applying the same provider again reconnects it with one listener.
	err := r.switchTo(t, func(s *Switch) {
		s.VM.Provider, s.Old, s.New = newRef, r.next.registered(newRef), r.next.registered(newRef)
	})
	if err != nil || r.next.serving() != 1 {
		t.Fatalf("repeat: %v, serving=%d", err, r.next.serving())
	}
}

func TestConcurrentSwitchesNeverLeaveTwoUplinks(t *testing.T) {
	r := newRig(t)
	r.link.log, r.old.log, r.next.log = nil, nil, nil
	var group sync.WaitGroup
	for i := range 8 {
		group.Go(func() {
			target, from := r.next.registered(newRef), r.old.registered(oldRef)
			if i%2 == 1 {
				target, from = from, target
			}
			_ = r.c.Switch(context.Background(), Switch{VM: r.vm, Old: from, New: target, Link: r.link,
				Commit: func() error { return nil }, Hold: func() error { return nil }})
		})
	}
	group.Wait()
	if total := r.old.serving() + r.next.serving(); total > 1 {
		t.Fatalf("%d uplinks serve one VM", total)
	}
}

func TestSwitchAfterARestartStillReleasesTheRecordedProvider(t *testing.T) {
	r := newRig(t)
	r.c = &Controller{LinkDown: time.Millisecond}
	if err := r.switchTo(t, nil); err != nil {
		t.Fatal(err)
	}
	if r.old.serving() != 0 || !slices.Contains(r.log, "old detach") {
		t.Fatalf("the recorded provider was not released: %v", r.log)
	}
}

func TestAttachRefusesToTouchForeignObjects(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, sock string){
		"regular file": func(t *testing.T, sock string) {
			if err := os.WriteFile(sock, []byte("user data"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"directory": func(t *testing.T, sock string) {
			if err := os.Mkdir(sock, 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"someone else's listener": func(t *testing.T, sock string) { listenInChild(t, sock) },
	} {
		t.Run(name, func(t *testing.T) {
			c := &Controller{}
			up := newUplink(t, "new", nil)
			vm := VM{Name: "Lab", Provider: newRef, Socket: filepath.Join(socketDir(t), "uplink.sock")}
			prepare(t, vm.Socket)
			before, err := os.Lstat(vm.Socket)
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Attach(t.Context(), vm, up.registered(newRef)); code(err) != "E_NETWORK_PROVIDER_ATTACH" {
				t.Fatalf("Attach = %v", err)
			}
			after, err := os.Lstat(vm.Socket)
			if err != nil || !os.SameFile(before, after) && before.Mode().IsRegular() {
				t.Fatalf("the object changed: %v", err)
			}
			if len(up.calls) != 0 || c.Served("Lab", newRef) {
				t.Fatalf("the provider was asked to serve: %v", up.calls)
			}
			if before.Mode().IsRegular() {
				if data, _ := os.ReadFile(vm.Socket); string(data) != "user data" {
					t.Fatalf("file content = %q", data)
				}
			}
		})
	}
}

func TestAttachReplacesAnAbandonedSocket(t *testing.T) {
	r := newRig(t)
	r.old.crash()
	r.c = &Controller{}
	if err := r.c.Attach(t.Context(), r.vm, r.next.registered(newRef)); err != nil {
		t.Fatal(err)
	}
	if pid, err := privsock.ListenerPID(r.vm.Socket); err != nil || pid != os.Getpid() {
		t.Fatalf("listener = %d, %v", pid, err)
	}
}

func TestTwoVMsNeverShareAChannel(t *testing.T) {
	r := newRig(t)
	other := r.vm
	other.Name = "Other"
	if err := r.c.Attach(t.Context(), other, r.next.registered(newRef)); code(err) != "E_NETWORK_PROVIDER_ATTACH" {
		t.Fatalf("Attach = %v", err)
	}
	if !r.c.Served("Lab", oldRef) || len(r.next.calls) != 0 {
		t.Fatal("the first VM's uplink must be untouched")
	}
	if err := r.c.Release(t.Context(), "Other"); err != nil || r.old.serving() != 1 {
		t.Fatalf("releasing another VM affected this one: %v", err)
	}
}

func (r *rig) restore(vm VM) Restore {
	return Restore{
		Name:   "Lab",
		Load:   func() (VM, error) { return vm, nil },
		Lookup: func(ref string) (uplink.Registered, bool) { return r.old.registered(ref), ref == oldRef },
		Link:   func() Link { return r.link },
		Report: func(event string, err error) { r.log = append(r.log, event) },
	}
}

func TestRestoreAfterTheSidecarDied(t *testing.T) {
	r := newRig(t)
	if !r.c.Restore(t.Context(), r.restore(r.vm)) || len(r.log) != 0 {
		t.Fatalf("a served VM must be left alone: %v", r.log)
	}
	r.old.crash()
	r.c.MarkStale("other.plugin")
	if !r.c.Served("Lab", oldRef) {
		t.Fatal("another plugin's exit must not mark this link")
	}
	r.c.MarkStale("old.plugin")
	if r.c.Served("Lab", oldRef) {
		t.Fatal("a link whose Sidecar exited serves nothing")
	}
	r.old.attachErr = errors.New("sidecar is backing off")
	if r.c.Restore(t.Context(), r.restore(r.vm)) {
		t.Fatal("a failed restore must be retried")
	}
	r.old.attachErr, r.log = nil, nil
	if !r.c.Restore(t.Context(), r.restore(r.vm)) {
		t.Fatal("restore failed")
	}
	want := []string{"old attach", "link false", "link true", EventRestored}
	if !slices.Equal(r.log, want) || !r.c.Served("Lab", oldRef) {
		t.Fatalf("steps = %v, want %v", r.log, want)
	}
}

func TestRestoreForgetsALinkWhoseProviderLeft(t *testing.T) {
	r := newRig(t)
	restore := r.restore(r.vm)
	restore.Lookup = func(string) (uplink.Registered, bool) { return uplink.Registered{}, false }
	if !r.c.Restore(t.Context(), restore) || r.c.Any() || r.old.serving() != 0 {
		t.Fatal("a disabled provider must be released and leave the guest offline")
	}
	if !slices.Contains(r.log, EventLost) {
		t.Fatalf("log = %v", r.log)
	}
}

func TestSyncRetriesWithinItsBudget(t *testing.T) {
	noWait := func(attempt int) (time.Duration, bool) { return 0, attempt < 3 }
	var s syncState
	passes := 0
	s.running = true
	s.run(func(context.Context) bool { passes++; return true }, noWait)
	if passes != 4 || s.running {
		t.Fatalf("passes=%d running=%v", passes, s.running)
	}
	passes, s.running = 0, true
	s.run(func(context.Context) bool { passes++; return passes < 2 }, noWait)
	if passes != 2 || s.running {
		t.Fatalf("retries stop once a pass succeeds: passes=%d", passes)
	}
	if d, ok := retryDelay(0); !ok || d != 5*time.Second {
		t.Fatalf("first retry delay = %v %v", d, ok)
	}
	if _, ok := retryDelay(5); ok {
		t.Fatal("the retry schedule must be finite")
	}
}

// listenInChild serves sock from another process until the test ends.
func listenInChild(t *testing.T, sock string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperListener$")
	cmd.Env = append(os.Environ(), "NETUPLINK_LISTEN="+sock)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("helper: %q %v", line, err)
	}
}

func TestHelperListener(t *testing.T) {
	sock := os.Getenv("NETUPLINK_LISTEN")
	if sock == "" {
		t.Skip("runs only as a helper process")
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	fmt.Println("ready")
	_, _ = os.Stdin.Read(make([]byte, 1))
}
