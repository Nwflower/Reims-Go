//go:build darwin && cgo

package app

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework AppKit
#include <stdlib.h>
int reimsSyncApplicationMenu(const char *snapshot);
*/
import "C"

import (
	"encoding/json"
	"errors"
	"sync/atomic"
	"unsafe"
)

var nativeMenuOwner atomic.Pointer[App]

func (a *App) syncApplicationMenu(groups []applicationMenuGroup) error {
	snapshot, err := json.Marshal(groups)
	if err != nil {
		return err
	}
	data := C.CString(string(snapshot))
	defer C.free(unsafe.Pointer(data))
	nativeMenuOwner.Store(a)
	if C.reimsSyncApplicationMenu(data) == 0 {
		return errors.New("macOS application menu is not ready")
	}
	return nil
}

//export reimsApplicationMenuClicked
func reimsApplicationMenuClicked(token C.int) {
	if a := nativeMenuOwner.Load(); a != nil {
		// Let AppKit finish handling the input before emitting back to WebKit.
		go a.emit("reims:application-menu-command", int(token))
	}
}
