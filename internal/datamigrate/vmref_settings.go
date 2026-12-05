package datamigrate

import (
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func migrateVMRefSettingsState(st *plugin.StateFile) bool {
	changed := false
	for _, rec := range st.Plugins {
		if rec == nil {
			continue
		}
		for key, values := range rec.VMSettings {
			if _, ok := driver.ParseVMRef(key); ok {
				continue
			}
			newKey := driver.NewVMRef(driver.BuiltinReimsMacOSDriverID, key).Key()
			if current, ok := rec.VMSettings[newKey]; ok {
				for k, v := range values {
					if _, exists := current[k]; !exists {
						current[k] = v
					}
				}
			} else {
				rec.VMSettings[newKey] = values
			}
			delete(rec.VMSettings, key)
			changed = true
		}
	}
	return changed
}
