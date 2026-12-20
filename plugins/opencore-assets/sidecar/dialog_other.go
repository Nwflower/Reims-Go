//go:build !windows

package main

import "errors"

// pickZipFile is only implemented on Windows, where the host runs.
func pickZipFile(string) (string, error) {
	return "", errors.New("the file dialog is only available on Windows")
}
