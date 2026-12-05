//go:build darwin && cgo

package app

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework AppKit
#include <AppKit/AppKit.h>
#include <stdlib.h>

static int reimsHasQQProtocolHandler(const char *uri) {
	@autoreleasepool {
		NSURL *url = [NSURL URLWithString:[NSString stringWithUTF8String:uri]];
		NSURL *appURL = [[NSWorkspace sharedWorkspace] URLForApplicationToOpenURL:url];
		return appURL && [[[NSBundle bundleWithURL:appURL] bundleIdentifier] isEqualToString:@"com.tencent.qq"];
	}
}

static int reimsOpenQQProtocol(const char *uri) {
	@autoreleasepool {
		NSURL *url = [NSURL URLWithString:[NSString stringWithUTF8String:uri]];
		return url && [[NSWorkspace sharedWorkspace] openURL:url];
	}
}
*/
import "C"

import (
	"errors"
	"unsafe"
)

func hasQQProtocolHandler() bool {
	uri := C.CString(qqGroupProtocolURL)
	defer C.free(unsafe.Pointer(uri))
	return C.reimsHasQQProtocolHandler(uri) != 0
}

func launchQQProtocol(uri string) error {
	clean, err := validateQQGroupProtocolURL(uri)
	if err != nil {
		return err
	}
	if !hasQQProtocolHandler() {
		return errQQNotInstalled
	}
	target := C.CString(clean)
	defer C.free(unsafe.Pointer(target))
	if C.reimsOpenQQProtocol(target) == 0 {
		return errors.New("macOS refused to open the QQ group invite")
	}
	return nil
}
