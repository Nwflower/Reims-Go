//go:build !darwin

package vmuse

import (
	"errors"
	"runtime"

	"github.com/Nwflower/reims-go/internal/corectl/processid"
	"github.com/Nwflower/reims-go/internal/host/window"
)

func processIdentity(pid uint32) (processid.Identity, error) {
	ct, ok := window.ProcessCreateTime(pid)
	if !ok || ct <= 0 {
		return processid.Identity{}, errors.New("VM process identity unavailable")
	}
	if runtime.GOOS == "linux" {
		id, err := processid.Current()
		if err != nil {
			return id, err
		}
		id.PID, id.StartTicks, id.CreateTime100ns = pid, ct, ct*100000
		return id, nil
	}
	return processid.Identity{PID: pid, CreateTime100ns: ct}, nil
}
