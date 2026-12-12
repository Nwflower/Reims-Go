//go:build windows

package secretstore

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

const Provider = "dpapi"

func Native() Store { return provider{dpapiPrefix, protectSecretBytes, unprotectSecretBytes} }

func protectSecretBytes(_ Scope, plain []byte) ([]byte, error) {
	input := windows.DataBlob{Size: uint32(len(plain))}
	if len(plain) > 0 {
		input.Data = &plain[0]
	}
	var output windows.DataBlob
	if err := windows.CryptProtectData(&input, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &output); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(output.Data)))
	if output.Size == 0 || output.Data == nil {
		return nil, ErrCorrupt
	}
	return append([]byte(nil), unsafe.Slice(output.Data, output.Size)...), nil
}

func unprotectSecretBytes(_ Scope, ciphertext []byte) ([]byte, error) {
	input := windows.DataBlob{Size: uint32(len(ciphertext))}
	if len(ciphertext) > 0 {
		input.Data = &ciphertext[0]
	}
	var output windows.DataBlob
	if err := windows.CryptUnprotectData(&input, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &output); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(output.Data)))
	if output.Size == 0 || output.Data == nil {
		return nil, ErrCorrupt
	}
	plain := unsafe.Slice(output.Data, output.Size)
	defer clear(plain)
	return append([]byte(nil), plain...), nil
}
