package packetbridge

import (
	"net"
	"strings"
	"unicode/utf16"

	"github.com/Microsoft/go-winio"
	"github.com/Nwflower/reims-go/internal/networkmsg"
	"golang.org/x/sys/windows"
)

const localPipePrefix = "\\\\.\\pipe\\"

func switchAddress(endpoint string) (string, error) {
	name := strings.TrimPrefix(endpoint, localPipePrefix)
	if strings.TrimSpace(name) == "" || name == "." || name == ".." ||
		strings.ContainsAny(name, "\\/:\x00") || len(utf16.Encode([]rune(name))) > 247 {
		return "", networkmsg.Error("legacy_transport", nil)
	}
	return localPipePrefix + name, nil
}

func listenSwitch(address string) (net.Listener, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	// A local-only, owner-only byte stream. Match the native 64 KiB buffers.
	return winio.ListenPipe(address, &winio.PipeConfig{
		InputBufferSize:    64 << 10,
		OutputBufferSize:   64 << 10,
		SecurityDescriptor: "D:P(A;;GA;;;" + user.User.Sid.String() + ")",
	})
}
