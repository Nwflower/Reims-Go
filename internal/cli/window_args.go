package cli

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/Nwflower/reims-go/internal/appwindow"
	"github.com/Nwflower/reims-go/internal/corectl"
	"github.com/Nwflower/reims-go/internal/dataroot"
)

// WindowArgs is the desktop window launch protocol shared between CLI and GUI.
type WindowArgs = appwindow.WindowArgs

// StartResult is the JSON payload written by the desktop window to
// WindowArgs.StartResult.
type StartResult = appwindow.StartResult

// ParseWindowArgs parses desktop window launch flags.
func ParseWindowArgs(args []string) (WindowArgs, bool) {
	return appwindow.ParseWindowArgs(args)
}

// ForwardVMClose routes a window close to the desktop that launched the guest.
func ForwardVMClose(name string, root ...string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if os.Getenv("REIMS_GO_FIRST_RUN") == "1" {
		pid, err := strconv.Atoi(os.Getenv("REIMS_GO_VM_CLOSE_PID"))
		if err != nil || pid <= 0 {
			return false
		}
		c, err := corectl.Discover(ctx, corectl.IsolatedCloseID(pid))
		if err != nil {
			return false
		}
		defer c.Close()
		if int(c.Info.PID) != pid || len(root) > 0 && root[0] != "" && !dataroot.SamePath(c.Info.DataRoot, root[0]) {
			return false
		}
		return c.CloseVM(ctx, name) == nil
	}
	sent, err := forwardCore(ctx, func(c *corectl.Client) error {
		var dir string
		if len(root) > 0 {
			dir = root[0]
		}
		if err := dataroot.CheckDesktopRoot(c.Info.DataRoot, dir); err != nil {
			return err
		}
		return c.CloseVM(ctx, name)
	}, func() (bool, error) {
		return legacyHandoff(WindowArgs{CloseVM: name}.Args())
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	return sent && err == nil
}
