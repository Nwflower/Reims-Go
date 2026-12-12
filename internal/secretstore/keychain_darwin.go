//go:build darwin && cgo

package secretstore

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>
#include <stdlib.h>

// The service and account identify one durable application key per user.
// No command line, environment variable or child process sees its bytes.
static OSStatus keychainKey(const char *account, UInt8 *bytes, int add) {
 CFStringRef name = CFStringCreateWithCString(NULL, account, kCFStringEncodingUTF8);
 if (!name) return errSecParam;
 CFMutableDictionaryRef q = CFDictionaryCreateMutable(NULL, 0,
   &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
 if (!q) {CFRelease(name); return errSecAllocate;}
 CFDictionarySetValue(q,kSecClass,kSecClassGenericPassword);
 CFDictionarySetValue(q,kSecAttrService,CFSTR("io.github.Nwflower.Reims-Go.plugin-secrets"));
 CFDictionarySetValue(q,kSecAttrAccount,name);
 CFRelease(name);
 OSStatus status;
 if (add) {
   CFDataRef data = CFDataCreate(NULL,bytes,32);
   if (!data) {CFRelease(q); return errSecAllocate;}
   CFDictionarySetValue(q,kSecValueData,data);
   CFRelease(data);
   status = SecItemAdd(q,NULL);
 } else {
   CFTypeRef result = NULL;
   CFDictionarySetValue(q,kSecReturnData,kCFBooleanTrue);
   status = SecItemCopyMatching(q,&result);
   if (status == errSecSuccess) {
     if (!result || CFGetTypeID(result)!=CFDataGetTypeID() || CFDataGetLength(result)!=32)
       status = errSecDecode;
     else CFDataGetBytes(result,CFRangeMake(0,32),bytes);
   }
   if (result) CFRelease(result);
 }
 CFRelease(q);
 return status;
}
*/
import "C"

import (
	"crypto/rand"
	"fmt"
	"unsafe"
)

const Provider = "keychain"

func Native() Store { return NewVault(keychainAccount("master-v1").load) }

type keychainAccount string

func (account keychainAccount) access(raw []byte, add bool) C.OSStatus {
	name := C.CString(string(account))
	defer C.free(unsafe.Pointer(name))
	op := C.int(0)
	if add {
		op = 1
	}
	return C.keychainKey(name, (*C.UInt8)(&raw[0]), op)
}

func (account keychainAccount) load(create bool) ([]byte, error) {
	raw := make([]byte, 32)
	status := account.access(raw, false)
	if status == C.errSecItemNotFound && create {
		rand.Read(raw)
		status = account.access(raw, true)
		if status == C.errSecDuplicateItem {
			// Another process won first initialization. Never overwrite its key.
			status = account.access(raw, false)
		}
	}
	if status == C.errSecSuccess {
		return raw, nil
	}
	clear(raw)
	return nil, keychainError(status)
}

func keychainError(status C.OSStatus) error {
	switch status {
	case C.errSecAuthFailed, C.errSecUserCanceled:
		return ErrDenied
	case C.errSecDecode:
		return ErrCorrupt
	default:
		return fmt.Errorf("%w (Keychain OSStatus %d)", ErrUnavailable, status)
	}
}
