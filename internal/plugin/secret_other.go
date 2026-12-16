//go:build !windows && !linux

package plugin

import "errors"

func protectSecretBytes([]byte) ([]byte, error) {
	return nil, errors.New("secret settings require Windows DPAPI")
}

func unprotectSecretBytes([]byte) ([]byte, error) {
	return nil, errors.New("secret settings require Windows DPAPI")
}
