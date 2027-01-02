package processid

import (
	"errors"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
)

func creationTime(pid uint32) (int64, error) {
	ct, ok := journal.ProcessCreateTime100ns(pid)
	if !ok {
		return 0, errors.New("GetProcessTimes failed")
	}
	return ct, nil
}

func alive(id Identity) (bool, error) {
	return journal.ProcessAliveCheck(id.PID, id.CreateTime100ns)
}
