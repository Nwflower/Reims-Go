package coreipc

import (
	"context"
	"crypto/rand"
	"net"
	"strings"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

const pipePrefix = `\\.\pipe\reims-core-`

// go-winio creates the first pipe exclusively, rejects remote clients and
// cancels overlapped ConnectNamedPipe/ReadFile/WriteFile on close.
func listenLocal() (net.Listener, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	return winio.ListenPipe(pipePrefix+rand.Text(), &winio.PipeConfig{
		SecurityDescriptor: "D:P(A;;GA;;;" + user.User.Sid.String() + ")",
		InputBufferSize:    64 << 10, OutputBufferSize: 64 << 10,
	})
}

func dialLocal(ctx context.Context, endpoint string) (net.Conn, error) {
	name, ok := strings.CutPrefix(endpoint, pipePrefix)
	if !ok || name == "" || strings.ContainsAny(name, `\/:.`) {
		return nil, ErrAuth
	}
	return winio.DialPipeContext(ctx, endpoint)
}

func identify(raw net.Conn, server bool) (Peer, error) {
	file, ok := raw.(interface{ Fd() uintptr })
	if !ok {
		return Peer{}, ErrAuth
	}
	getPID := windows.GetNamedPipeServerProcessId
	if server {
		getPID = windows.GetNamedPipeClientProcessId
	}
	var pid uint32
	if err := getPID(windows.Handle(file.Fd()), &pid); err != nil || pid == 0 {
		return Peer{}, ErrAuth
	}

	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return Peer{}, err
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if err = windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return Peer{}, err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return Peer{}, err
	}
	self, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || !self.User.Sid.Equals(user.User.Sid) {
		return Peer{}, ErrAuth
	}
	var created, exited, kernel, cpu windows.Filetime
	if err = windows.GetProcessTimes(process, &created, &exited, &kernel, &cpu); err != nil {
		return Peer{}, err
	}
	return Peer{PID: int(pid), CreateTime100ns: int64(created.HighDateTime)<<32 | int64(created.LowDateTime)}, nil
}
