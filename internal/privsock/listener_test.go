package privsock

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/Nwflower/reims-go/internal/testutil/socketdir"
)

// socketDir stays under the sun_path limit even under a long test TEMP.
func socketDir(t *testing.T) string { return socketdir.New(t) }

func listen(t *testing.T, path string) *net.UnixListener {
	t.Helper()
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	unix := l.(*net.UnixListener)
	unix.SetUnlinkOnClose(false)
	t.Cleanup(func() { _ = unix.Close() })
	return unix
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func TestListenerPIDNamesTheListeningProcess(t *testing.T) {
	sock := filepath.Join(socketDir(t), "u.sock")
	if _, err := ListenerPID(sock); !errors.Is(err, ErrNoListener) {
		t.Fatalf("missing socket = %v", err)
	}
	l := listen(t, sock)
	pid, err := ListenerPID(sock)
	if err != nil || pid != os.Getpid() {
		t.Fatalf("pid = %d, %v; want %d", pid, err, os.Getpid())
	}
	_ = l.Close()
	if _, err := ListenerPID(sock); !errors.Is(err, ErrNoListener) {
		t.Fatalf("closed listener = %v", err)
	}
}

func TestRemoveStaleDeletesOnlyAnAbandonedSocket(t *testing.T) {
	sock := filepath.Join(socketDir(t), "u.sock")
	if err := RemoveStale(sock); err != nil {
		t.Fatalf("missing socket = %v", err)
	}
	l := listen(t, sock)
	if err := RemoveStale(sock); !errors.Is(err, ErrInUse) || !exists(sock) {
		t.Fatalf("a served socket must stay: %v", err)
	}
	_ = l.Close()
	if err := RemoveStale(sock); err != nil || exists(sock) {
		t.Fatalf("an abandoned socket must go: %v", err)
	}
}

func TestRemoveStaleKeepsEverythingThatIsNotASocket(t *testing.T) {
	dir := socketDir(t)
	file := filepath.Join(dir, "uplink.sock")
	if err := os.WriteFile(file, []byte("user data"), 0o600); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(dir, "folder.sock")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, folder} {
		if err := RemoveStale(path); !errors.Is(err, ErrUnmanaged) {
			t.Fatalf("%s = %v", path, err)
		}
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "user data" || !exists(folder) {
		t.Fatalf("unmanaged objects changed: %q %v", data, err)
	}
}

// linkDir makes link point at target: a junction on Windows, which needs no
// privilege, and a symbolic link elsewhere.
func linkDir(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("junction: %v: %s", err, out)
		}
		return
	}
	// A relative target would resolve against the link's folder and dangle.
	abs, err := filepath.Abs(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(abs, link); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveStaleRefusesASocketBehindALinkedDirectory(t *testing.T) {
	real := socketDir(t)
	sock := filepath.Join(real, "u.sock")
	_ = listen(t, sock).Close()
	link := filepath.Join(socketDir(t), "l")
	linkDir(t, real, link)
	t.Cleanup(func() { _ = os.Remove(link) })
	if !exists(filepath.Join(link, "u.sock")) {
		t.Fatal("the link does not reach the socket")
	}
	if err := RemoveStale(filepath.Join(link, "u.sock")); !errors.Is(err, ErrUnmanaged) || !exists(sock) {
		t.Fatalf("a socket reached through a link must stay: %v", err)
	}
}

func TestRemoveStaleKeepsALinkToAnotherSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file symlinks need a privilege on Windows; the junction case covers reparse points")
	}
	dir := socketDir(t)
	target := filepath.Join(dir, "other.sock")
	listen(t, target)
	link := filepath.Join(dir, "u.sock")
	if err := os.Symlink(filepath.Base(target), link); err != nil {
		t.Fatal(err)
	}
	if err := RemoveStale(link); !errors.Is(err, ErrUnmanaged) || !exists(link) || !exists(target) {
		t.Fatalf("a symlink must stay: %v", err)
	}
}
