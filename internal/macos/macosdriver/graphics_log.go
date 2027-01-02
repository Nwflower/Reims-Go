package macosdriver

import (
	"os"
	"path/filepath"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
)

type graphicsLogStatus struct {
	modified time.Time
	size     int64
	disabled bool
}

func (d *ReimsMacOSDriver) graphicsDisabled(dir string) bool {
	if dir == "" {
		return false
	}
	st, err := os.Stat(filepath.Join(dir, "logs", "fyrun.log"))
	if err != nil {
		d.graphicsLogs.Delete(dir)
		return false
	}
	if v, ok := d.graphicsLogs.Load(dir); ok {
		old := v.(graphicsLogStatus)
		if old.modified.Equal(st.ModTime()) && old.size == st.Size() {
			return old.disabled
		}
	}
	log, err := (fyrun.Manager{}).ReadLogs(dir, false)
	if err != nil {
		return false
	}
	disabled := host.GuestGraphicsDisabled(log)
	d.graphicsLogs.Store(dir, graphicsLogStatus{st.ModTime(), st.Size(), disabled})
	return disabled
}
