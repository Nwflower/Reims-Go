//go:build linux

package secretstore

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

// Provider is the stable host credential identifier on Linux.
const Provider = "secret_service"

const (
	masterAccount       = "master-v1"
	secretServiceOrigin = "secret_service"
)

func Native() Store { return newVault(secretServicePrefix, loadMasterKey) }

// loadMasterKey prefers an existing local fallback key when Secret Service was
// never recorded as the origin, so logging into a desktop keyring later cannot
// silently strand credentials created offline. Conversely, once Secret Service
// owns the master key, a later headless session refuses to mint a fallback key.
// Reads never create a key, and the fallback file stays in the user config dir
// (outside the data root) so copying a data folder never migrates the key.
func loadMasterKey(create bool) ([]byte, error) {
	path, err := fallbackKeyPath()
	if err != nil {
		return nil, err
	}
	originPath, err := keyOriginPath()
	if err != nil {
		return nil, err
	}
	origin, err := readKeyOrigin(originPath)
	if err != nil {
		return nil, err
	}
	if origin != secretServiceOrigin {
		if raw, err := readMasterFile(path); err == nil {
			return raw, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	raw, err := secretServiceMasterKey(masterAccount, create)
	if err == nil {
		if markErr := writeKeyOrigin(originPath, secretServiceOrigin); markErr != nil {
			clear(raw)
			return nil, markErr
		}
		return raw, nil
	}
	if !secretServiceUnavailable(err) {
		return nil, err
	}
	if origin == secretServiceOrigin {
		return nil, fmt.Errorf("%w: unlock Secret Service to use saved plugin secrets", ErrUnavailable)
	}
	return fallbackMasterKey(path, create)
}

func fallbackKeyPath() (string, error) {
	dir, err := secretConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "plugin-secrets.master"), nil
}

func keyOriginPath() (string, error) {
	dir, err := secretConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "plugin-secrets.origin"), nil
}

func secretConfigDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return filepath.Join(dir, "reims-go"), nil
}

func readKeyOrigin(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

func writeKeyOrigin(path, origin string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	if err := atomicfile.Write(path, []byte(origin+"\n"), 0o600); err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return nil
}

func readMasterFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(raw) != 32 {
		return nil, ErrCorrupt
	}
	return raw, nil
}

func fallbackMasterKey(path string, create bool) ([]byte, error) {
	raw, err := readMasterFile(path)
	if err == nil {
		return raw, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if !create {
		return nil, ErrUnavailable
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	raw = make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return readMasterFile(path)
		}
		clear(raw)
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	_, writeErr := f.Write(raw)
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(path)
		clear(raw)
		if writeErr != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnavailable, writeErr)
		}
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, closeErr)
	}
	return raw, nil
}
