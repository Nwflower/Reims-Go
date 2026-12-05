package config

import (
	"path/filepath"
	"testing"
	"testing/synctest"

	"golang.org/x/sys/windows"
)

func TestConfigRecoversFromWindowsSharingConflict(t *testing.T) {
	for _, operation := range []string{"load", "save"} {
		t.Run(operation, func(t *testing.T) {
			cfg := Config{DataRoot: t.TempDir(), ActiveRuntime: "first"}
			path := filepath.Join(cfg.DataRoot, "reims-go.json")
			if err := Save(path, &cfg); err != nil {
				t.Fatal(err)
			}
			name, err := windows.UTF16PtrFromString(path)
			if err != nil {
				t.Fatal(err)
			}
			handle, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
			if err != nil {
				t.Fatal(err)
			}
			synctest.Test(t, func(t *testing.T) {
				result := make(chan error, 1)
				go func() {
					if operation == "load" {
						_, err := LoadExisting(path)
						result <- err
						return
					}
					cfg.ActiveRuntime = "second"
					result <- Save(path, &cfg)
				}()
				synctest.Wait() // The operation has reached its first retry.
				if err := windows.CloseHandle(handle); err != nil {
					t.Fatal(err)
				}
				if err := <-result; err != nil {
					t.Fatal(err)
				}
			})
			got, err := LoadExisting(path)
			if err != nil || got.ActiveRuntime != cfg.ActiveRuntime {
				t.Fatalf("load after %s: got %+v, err %v", operation, got, err)
			}
		})
	}
}
