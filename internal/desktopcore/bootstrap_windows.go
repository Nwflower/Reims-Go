package desktopcore

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"

	"github.com/Nwflower/reims-go/internal/coreipc"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/uishell"
)

const UIArg = "--desktop-ui"

func readBootstrap(in io.ReadCloser) (uishell.Credentials, error) {
	defer in.Close()
	var c uishell.Credentials
	if err := json.NewDecoder(io.LimitReader(in, 8192)).Decode(&c); err != nil ||
		c.Core.PID != os.Getppid() || c.Core.PID <= 0 || c.Core.CreateTime100ns <= 0 ||
		c.Token == (coreipc.Token{}) || c.AssetToken == (coreipc.Token{}) || c.Token == c.AssetToken {
		return uishell.Credentials{}, coreipc.ErrAuth
	}
	return c, nil
}

// RunView owns only the pipe and Wails. The process waiter also covers
// parent loss while the renderer is starting, before the IPC watch runs.
func RunView(shell *uishell.Shell, assets fs.FS) error {
	c, err := readBootstrap(os.Stdin)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		if prociso.WaitProcessExit(ctx, uint32(c.Core.PID), uint64(c.Core.CreateTime100ns)) == nil {
			os.Exit(0)
		}
	}()
	shell.CoreWatchdog = true
	return shell.Run(ctx, c, assets)
}
