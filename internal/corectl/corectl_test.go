package corectl

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/corectl/processid"
	"github.com/Nwflower/reims-go/internal/coreipc"
	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const testID = "test-core"

func sandbox(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, key := range []string{"LOCALAPPDATA", "XDG_CONFIG_HOME", "HOME"} {
		t.Setenv(key, dir)
	}
	return dir
}

func startTest(t *testing.T, opts Options) *InstanceLock {
	t.Helper()
	lock, err := AcquireInstanceLock(testID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := lock.Start(opts); err != nil {
		t.Fatal(err)
	}
	return lock
}

func connect(t *testing.T) *Client {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c, err := Discover(ctx, testID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestInstanceAndForwarding(t *testing.T) {
	root := sandbox(t)
	second := make(chan SecondInstance, 1)
	closeVM := make(chan string, 1)
	lock := startTest(t, Options{
		AppVersion: "v1.0.1", DataRoot: func() string { return root }, UIAttached: func() bool { return true },
		SecondInstance: func(_ context.Context, req SecondInstance) error { second <- req; return nil },
		CloseVM: func(_ context.Context, name, dir string) error {
			if dir != root {
				return errors.New("wrong close root")
			}
			closeVM <- name
			return nil
		},
	})
	if _, err := AcquireInstanceLock(testID); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		for path, want := range map[string]os.FileMode{lock.dir: 0700, filepath.Join(lock.dir, recordName): 0600} {
			st, err := os.Stat(path)
			if err != nil || st.Mode().Perm() != want {
				t.Fatalf("private path %s: %v %v", path, st, err)
			}
		}
	}
	c := connect(t)
	id, err := processid.Current()
	if err != nil || c.Info.Identity != id || c.Info.DataRoot != root || !c.Info.UIAttached || c.Info.AppVersion != "v1.0.1" {
		t.Fatalf("ping %+v %v", c.Info, err)
	}
	req := SecondInstance{[]string{"--start-vm=测试 1"}, root}
	if err := c.SecondInstance(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if got := <-second; got.WorkingDirectory != root || !slices.Equal(got.Args, req.Args) {
		t.Fatal(got)
	}
	if err := c.CloseVM(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	if got := <-closeVM; got != "test" {
		t.Fatal(got)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Discover(t.Context(), testID); !errors.Is(err, ErrNotRunning) {
		t.Fatal(err)
	}
	next, err := AcquireInstanceLock(testID)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	if _, err := Discover(t.Context(), testID); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unpublished lock: %v", err)
	}
}

func TestDiscoveryAuthenticationAndReusedPID(t *testing.T) {
	root := sandbox(t)
	lock := startTest(t, Options{AppVersion: "v1", DataRoot: func() string { return root }})
	path := filepath.Join(lock.dir, recordName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r record
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	write := func(rec record) {
		t.Helper()
		if err := atomicfile.WriteJSON(path, rec, 0600); err != nil {
			t.Fatal(err)
		}
	}
	bad := r
	bad.Token[0] ^= 1
	write(bad)
	if _, err := Discover(t.Context(), testID); !errors.Is(err, coreipc.ErrAuth) {
		t.Fatalf("wrong token: %v", err)
	}
	bad = r
	bad.AppVersion = "unexpected"
	write(bad)
	if _, err := Discover(t.Context(), testID); !errors.Is(err, coreipc.ErrAuth) {
		t.Fatalf("wrong ping version: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" {
		r.StartTicks++
		r.CreateTime100ns += 100_000
	} else {
		r.CreateTime100ns++
	}
	write(r)
	if _, err := Discover(t.Context(), testID); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("PID reuse: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale file: %v", err)
	}
}

func TestUpdateGateAndAcknowledgement(t *testing.T) {
	root := sandbox(t)
	var active, drained atomic.Bool
	quit := make(chan struct{})
	lock := startTest(t, Options{
		AppVersion: "v2", DataRoot: func() string { return root }, NativeActive: active.Load,
		Resume: func() { drained.Store(false) },
		Drain:  func(context.Context) error { drained.Store(true); return nil }, Quit: func() { close(quit) },
	})
	c := connect(t)
	blocked := func() {
		t.Helper()
		if _, err := c.PrepareUpdate(t.Context()); !errors.Is(err, ErrUpdateBlockedByNativeSession) || drained.Load() {
			t.Fatalf("native guard: %v drain=%v", err, drained.Load())
		}
	}
	active.Store(true)
	blocked()
	active.Store(false)
	store := journal.NewStore(root)
	session, err := store.TryAcquireSessionLock()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Release()
	blocked()
	session.Release()
	if err := store.Save(&journal.SessionJournal{State: journal.StateActiveGuest}); err != nil {
		t.Fatal(err)
	}
	blocked()
	if err := os.WriteFile(store.JournalPath(), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	blocked()
	if err := store.Remove(); err != nil {
		t.Fatal(err)
	}
	c.Info.AppVersion = "stale"
	if _, err := c.PrepareUpdate(t.Context()); err == nil || drained.Load() {
		t.Fatal("wrong version accepted")
	}
	c.Info.AppVersion = "v2"
	target, err := c.PrepareUpdate(t.Context())
	if err != nil || !drained.Load() || target.CorePID != c.Info.PID || target.CoreCreateTime != c.Info.CreateTime100ns {
		t.Fatalf("target=%+v %v", target, err)
	}
	select {
	case <-quit:
	case <-time.After(3 * time.Second):
		t.Fatal("Core did not quit")
	}
	if h, err := store.TryAcquireSessionLock(); !errors.Is(err, journal.ErrSessionActive) {
		if h != nil {
			h.Release()
		}
		t.Fatal("session lock released before close", err)
	}
	if err := store.CheckPreflightClean(); !errors.Is(err, journal.ErrRecoveryInProgress) {
		t.Fatal("recovery lock released before close", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckPreflightClean(); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateRequiresResumeAndRollsBackOnTimeout(t *testing.T) {
	root := sandbox(t)
	lock, err := AcquireInstanceLock(testID)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	resumed := make(chan struct{})
	opts := Options{AppVersion: "v1", DataRoot: func() string { return root }, NativeActive: func() bool { return false },
		Drain: func(context.Context) error { return nil }, Quit: func() { t.Error("quit without confirmation") }}
	if err := lock.Start(opts); err == nil {
		t.Fatal("irreversible drain accepted")
	}
	opts.Resume = func() { close(resumed) }
	if err := lock.Start(opts); err != nil {
		t.Fatal(err)
	}
	c := connect(t)
	var target UpdateTarget
	if err := c.conn.Call(t.Context(), prepareUpdate, updateRequest{"v1", root}, &target); err != nil || target.Confirmation == "" {
		t.Fatalf("prepare: %v", err)
	}
	select {
	case <-resumed:
	case <-time.After(8 * time.Second):
		t.Fatal("confirmation timeout did not resume")
	}
	if err := journal.NewStore(root).CheckPreflightClean(); err != nil {
		t.Fatal(err)
	}
	if err := c.conn.Call(t.Context(), confirmUpdate, target.Confirmation, nil); err == nil {
		t.Fatal("expired confirmation accepted")
	}
}

func TestUpdateRejectsRootChangeAtConfirmation(t *testing.T) {
	root, other := sandbox(t), t.TempDir()
	var changed, resumed, quit atomic.Bool
	startTest(t, Options{AppVersion: "v1", DataRoot: func() string {
		if changed.Load() {
			return other
		}
		return root
	}, NativeActive: func() bool { return false },
		Drain: func(context.Context) error { return nil }, Resume: func() { resumed.Store(true) }, Quit: func() { quit.Store(true) }})
	c := connect(t)
	var target UpdateTarget
	if err := c.conn.Call(t.Context(), prepareUpdate, updateRequest{"v1", root}, &target); err != nil || target.Confirmation == "" {
		t.Fatal(err)
	}
	changed.Store(true)
	if err := c.conn.Call(t.Context(), confirmUpdate, target.Confirmation, nil); err == nil || !resumed.Load() || quit.Load() {
		t.Fatalf("changed root committed: %v", err)
	}
	if err := journal.NewStore(root).CheckPreflightClean(); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateDisconnectDoesNotCommit(t *testing.T) {
	for _, early := range []bool{true, false} {
		t.Run(fmt.Sprintf("duringDrain=%t", early), func(t *testing.T) {
			root := sandbox(t)
			draining := make(chan struct{})
			resumed := make(chan struct{})
			var quit atomic.Bool
			lock := startTest(t, Options{AppVersion: "v1", DataRoot: func() string { return root }, NativeActive: func() bool { return false },
				Drain: func(ctx context.Context) error {
					close(draining)
					if early {
						<-ctx.Done()
					}
					return nil
				},
				Resume: func() { close(resumed) }, Quit: func() { quit.Store(true) },
			})
			client := connect(t)
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			store := journal.NewStore(root)
			if early {
				done := make(chan error, 1)
				go func() { _, err := client.PrepareUpdate(ctx); done <- err }()
				select {
				case <-draining:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				client.Close()
				if err := <-done; err == nil {
					t.Fatal("lost reply accepted")
				}
			} else {
				var target UpdateTarget
				if err := client.conn.Call(ctx, prepareUpdate, updateRequest{"v1", root}, &target); err != nil || target.Confirmation == "" {
					t.Fatalf("prepare: %v", err)
				}
				if err := store.CheckPreflightClean(); !errors.Is(err, journal.ErrRecoveryInProgress) {
					t.Fatal("guard not held", err)
				}
				if err := client.conn.Call(ctx, confirmUpdate, "wrong", nil); err == nil {
					t.Fatal("wrong confirmation accepted")
				}
				if err := connect(t).conn.Call(ctx, confirmUpdate, target.Confirmation, nil); err == nil {
					t.Fatal("other client committed")
				}
				client.Close()
			}
			select {
			case <-resumed:
			case <-ctx.Done():
				t.Fatal("drain not undone")
			}
			if err := lock.Close(); err != nil {
				t.Fatal(err)
			}
			if err := store.CheckPreflightClean(); err != nil || quit.Load() {
				t.Fatalf("guard=%v quit=%v", err, quit.Load())
			}
		})
	}
}

func TestNativeSessionAppearsDuringDrain(t *testing.T) {
	root := sandbox(t)
	store := journal.NewStore(root)
	quit := make(chan struct{})
	startTest(t, Options{
		AppVersion: "v1", DataRoot: func() string { return root },
		NativeActive: func() bool { return false },
		Drain:        func(context.Context) error { return store.Save(&journal.SessionJournal{State: journal.StateOverlayUp}) },
		Resume:       func() {},
		Quit:         func() { close(quit) },
	})
	client := connect(t)
	if _, err := client.PrepareUpdate(t.Context()); !errors.Is(err, ErrUpdateBlockedByNativeSession) {
		t.Fatal(err)
	}
	client.Close()
	select {
	case <-quit:
		t.Fatal("unsafe quit")
	default:
	}
}

func TestChildDiscoveryAndCrash(t *testing.T) {
	if root := os.Getenv("REIMS_TEST_CORE_CHILD"); root != "" {
		startTest(t, Options{AppVersion: "v3", DataRoot: func() string { return root }})
		fmt.Println("ready")
		_, _ = bufio.NewReader(os.Stdin).ReadByte()
		return
	}
	root := sandbox(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestChildDiscoveryAndCrash$")
	cmd.Env = append(os.Environ(), "REIMS_TEST_CORE_CHILD="+root)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("child startup %q: %v", line, err)
	}
	c := connect(t)
	if int(c.Info.PID) != cmd.Process.Pid || c.Info.DataRoot != root {
		t.Fatal(c.Info)
	}
	if _, err := AcquireInstanceLock(testID); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatal(err)
	}
	c.Close()
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if _, err := Discover(ctx, testID); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("dead process: %v", err)
	}
	dir, _ := instanceDir(testID)
	if _, err := os.Stat(filepath.Join(dir, recordName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
