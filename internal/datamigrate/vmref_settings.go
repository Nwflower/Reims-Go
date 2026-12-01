package datamigrate

import (
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// migrateVMRefSettings qualifies legacy per-VM plugin settings with the only
// driver that existed before VMRef. Existing qualified keys win field by field.
func migrateVMRefSettings(dataRoot string) error {
	store := plugin.NewStateStore(plugin.NewPluginsLayout(dataRoot).Root)
	st, err := store.Load()
	if err != nil {
		return err
	}
	if migrateVMRefSettingsState(st) {
		return store.Save(st)
	}
	return nil
}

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
