package datamigrate

import (
	"github.com/Nwflower/reims-go/internal/macos/guest"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// migrateGuestAndVMRef performs the released-format transformations together,
// loading and saving state.json once so .bak preserves the pre-upgrade file.
func migrateGuestAndVMRef(dataRoot string) error {
	if err := backfillOwnerMarkers(dataRoot); err != nil {
		return err
	}
	store := plugin.NewStateStore(plugin.NewPluginsLayout(dataRoot).Root)
	st, err := store.Load()
	if err != nil {
		return err
	}
	guestChanged := guest.MigrateState(st)
	vmRefChanged := migrateVMRefSettingsState(st)
	if guestChanged || vmRefChanged {
		if err := store.Save(st); err != nil {
			return err
		}
	}
	return guest.MigrateLedgers(dataRoot)
}
