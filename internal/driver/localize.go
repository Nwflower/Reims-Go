package driver

import (
	"slices"

	"github.com/Nwflower/reims-go/internal/plugin"
)

// LocalizeSummaries returns a copy of list with active Language Pack
// pluginOverrides applied to each driver's Name, CreateSchema, and SettingsSchema.
func LocalizeSummaries(list []DriverSummary, mgr *plugin.Manager) []DriverSummary {
	if mgr == nil || len(list) == 0 {
		return list
	}
	reg := mgr.Registry()
	out := slices.Clone(list)
	for i := range out {
		s := &out[i]
		if reg != nil {
			if owner, _ := reg.GuestDriverOwner(s.ID); owner != "" && owner != s.ID {
				s.Name = mgr.LocalizePluginField(owner, s.Name, "driver."+s.ID+".name", "driver.name")
				s.CreateSchema = mgr.LocalizeSettingsSchema(owner, s.CreateSchema, "create")
				s.SettingsSchema = mgr.LocalizeSettingsSchema(owner, s.SettingsSchema)
			}
		}
		s.Name = mgr.LocalizePluginName(s.ID, s.Name, "driver."+s.ID+".name", "driver.name")
		s.CreateSchema = mgr.LocalizeSettingsSchema(s.ID, s.CreateSchema, "create")
		s.SettingsSchema = mgr.LocalizeSettingsSchema(s.ID, s.SettingsSchema)
	}
	return out
}
