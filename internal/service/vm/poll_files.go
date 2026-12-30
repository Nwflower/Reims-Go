package vm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/vmstart"
)

// FileStamp tracks the small JSON files rewritten by VM settings and install
// supervision. Missing files have a stable stamp; transient errors are retried.
type FileStamp struct {
	path     string
	size     int64
	modified time.Time
	pid      int
}

func stamp(dir, file string, pid int) (FileStamp, bool) {
	if dir == "" {
		return FileStamp{}, false
	}
	s := FileStamp{path: filepath.Join(dir, file), pid: pid}
	st, err := os.Stat(s.path)
	if os.IsNotExist(err) {
		s.size = -1
		return s, true
	}
	if err != nil {
		return FileStamp{}, false
	}
	s.size, s.modified = st.Size(), st.ModTime()
	return s, true
}

func AspectSetting(dir string, pid int, last FileStamp, enabled bool) (FileStamp, bool) {
	current, ok := stamp(dir, ".reims-go-display.json", pid)
	if ok && current == last {
		return last, enabled
	}
	if !ok {
		return FileStamp{}, enabled
	}
	if current.size < 0 {
		return current, false
	}
	data, err := os.ReadFile(current.path)
	var cfg vmstart.VMDisplayConfig
	if err != nil || json.Unmarshal(data, &cfg) != nil {
		return FileStamp{}, enabled
	}
	return current, cfg.LockAspectRatio
}

// IdleProfiles remembers only successful negative checks. The poller owns it.
type IdleProfiles map[string]FileStamp

func (c *IdleProfiles) NeedsContinuation(vm driver.VMInfo, sup driver.InstallSupervisor) bool {
	ref := vm.Ref()
	if c == nil || ref.DriverID != driver.BuiltinStambhaDriverID {
		needed, err := sup.NeedsContinuation(vm.Name)
		return err == nil && needed
	}
	key := ref.Key()
	current, ok := stamp(vm.Directory, "stambha.json", processID(vm.PID))
	if ok && (*c)[key] == current {
		return false
	}
	needed, err := sup.NeedsContinuation(vm.Name)
	if ok && err == nil && !needed {
		if *c == nil {
			*c = make(IdleProfiles)
		}
		(*c)[key] = current
	} else {
		delete(*c, key)
	}
	return err == nil && needed
}
