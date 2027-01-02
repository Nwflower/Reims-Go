package registry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Nwflower/reims-go/pkg/atomicfile"
	"github.com/pelletier/go-toml/v2"
)

const (
	FyRunExtrasFile   = ".reims-go-fyrun-peripherals.toml"
	FyRunConfigBackup = "vm.toml.pre-compat"
)

// The controller rewrites vm.toml from a closed schema. Keep FyRun-only
// tables separately. In memory, FyUSB never shadows the controller's [[usb]].
const FyUSB = "reims-go-fyrun-usb"

type fyExtras struct {
	raw    []byte
	doc    VMConfig
	repair bool
}

// ctl validates this at launch, after "show" has already succeeded.
var ctlGPU = regexp.MustCompile("^[[:xdigit:]]{1,8}:[[:xdigit:]]{1,8}$")

func needsRepair(c VMConfig) bool {
	_, legacyLogs := c["logs"].(bool)
	return legacyLogs || c["log_level"] != nil || c.Table("usb") != nil || c.Table("wireless") != nil ||
		c.Table("input") != nil || c.Table("virtio_fs") != nil || privateGPU(c)
}

func privateGPU(c VMConfig) bool {
	s, ok := c.Table("gpu")["select"].(string)
	return ok && !ctlGPU.MatchString(s)
}

// NormalizeLogs upgrades the boolean and the old top-level level together.
func NormalizeLogs(c VMConfig) map[string]any {
	logs := c.Table("logs")
	if logs == nil {
		logs = map[string]any{"enabled": c["logs"] == true}
		c["logs"] = logs
	}
	if logs["level"] == nil {
		logs["level"] = "info"
	}
	if level, ok := c["log_level"].(string); ok && level != "" {
		logs["level"] = level
	}
	if logs["enabled"] == nil {
		logs["enabled"] = false
	}
	delete(c, "log_level")
	return logs
}

func loadFyExtras(dir string, c VMConfig) (*fyExtras, error) {
	e := &fyExtras{doc: VMConfig{}, repair: needsRepair(c)}
	path := filepath.Join(dir, FyRunExtrasFile)
	raw, err := os.ReadFile(path)
	if err == nil {
		if err = toml.Unmarshal(raw, &e.doc); err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		e.raw = raw
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if _, ok := c[FyUSB]; ok {
		return nil, fmt.Errorf("reserved FyRun key %s in vm.toml", FyUSB)
	}
	if usb := c.Table("usb"); usb != nil {
		c[FyUSB] = usb
		delete(c, "usb")
	} else if usb = e.doc.Table("usb"); usb != nil {
		c[FyUSB] = usb
	}
	for _, key := range []string{"input", "virtio_fs"} {
		if c[key] == nil && e.doc[key] != nil {
			c[key] = e.doc[key]
		}
	}
	if w := e.doc.Table("wireless"); w != nil && c["wireless"] == nil {
		c["wireless"] = w
	}
	// A native ctl selection always wins over a previously saved FyRun picker.
	if sel, ok := e.doc["gpu_select"].(string); ok && c.Table("gpu")["select"] == nil {
		if c.Table("gpu") == nil {
			c["gpu"] = map[string]any{}
		}
		c.Table("gpu")["select"] = sel
	}
	return e, nil
}

// ReadFyRunConfig merges the sidecar for FyRun consumers only.
func ReadFyRunConfig(dir string) (VMConfig, error) {
	c, err := ReadVMConfig(dir)
	if err != nil {
		return nil, err
	}
	e, err := loadFyExtras(dir, c)
	if err != nil {
		return nil, err
	}
	if enabled, ok := c["wireless"].(bool); ok && e.doc.Table("wireless") != nil {
		w := e.doc.Table("wireless")
		w["enabled"] = enabled
		c["wireless"] = w
	}
	return c, nil
}

func (s Store) UpdateFyRunConfig(ctx context.Context, dir string, change func(VMConfig) error) error {
	return writeVM(ctx, s.Dir, dir, false, true, change)
}

// RepairFyRunConfigLocked is for cold boot and rollback, whose callers
// already own the operation lock. Never take the registry lock inside it.
func RepairFyRunConfigLocked(ctx context.Context, dir string) error {
	raw, c, err := loadVM(dir)
	if err != nil {
		return err
	}
	if !needsRepair(c) {
		return nil
	}
	e, err := loadFyExtras(dir, c)
	if err != nil {
		return err
	}
	return e.save(ctx, dir, raw, c)
}

func (e *fyExtras) save(ctx context.Context, dir string, raw []byte, c VMConfig) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c["logs"] != nil || c["log_level"] != nil {
		NormalizeLogs(c)
	}
	delete(e.doc, "gpu_select")
	if privateGPU(c) {
		sel := strings.TrimSpace(c.Table("gpu")["select"].(string))
		if sel != "" && !strings.EqualFold(sel, "auto") {
			e.doc["gpu_select"] = sel
		}
		delete(c.Table("gpu"), "select")
	}
	delete(e.doc, "usb")
	if usb := c.Table(FyUSB); usb != nil {
		e.doc["usb"] = usb
	}
	delete(c, FyUSB)
	for _, key := range []string{"input", "virtio_fs"} {
		if t := c.Table(key); t != nil {
			e.doc[key] = t
			delete(c, key)
		}
	}
	if w := c.Table("wireless"); w != nil {
		e.doc["wireless"] = w
		c["wireless"] = w["enabled"] == true
	} else if enabled, ok := c["wireless"].(bool); ok {
		w := e.doc.Table("wireless")
		if w == nil {
			w = map[string]any{}
			e.doc["wireless"] = w
		}
		w["enabled"] = enabled
	}
	if e.repair {
		backup := filepath.Join(dir, FyRunConfigBackup)
		if st, err := os.Lstat(backup); os.IsNotExist(err) {
			if err = atomicfile.Write(backup, raw, 0600); err != nil {
				return err
			}
		} else if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
			return errors.New("invalid vm.toml compatibility backup")
		}
	}
	path := filepath.Join(dir, FyRunExtrasFile)
	next, err := toml.Marshal(e.doc)
	if err != nil {
		return err
	}
	changed := !bytes.Equal(e.raw, next)
	if changed {
		if err = atomicfile.Write(path, next, 0600); err != nil {
			return err
		}
	}
	err = publish(ctx, filepath.Join(dir, "vm.toml"), raw, c)
	if err == nil || !changed {
		return err
	}
	if e.raw == nil {
		return errors.Join(err, os.Remove(path))
	}
	return errors.Join(err, atomicfile.Write(path, e.raw, 0600))
}
