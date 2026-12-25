//go:build !windows && !linux

package host

import "os"

// ListDrives returns the home directory's volume on dev/preview hosts.
func ListDrives() []Drive {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	free, _ := FreeGB(home)
	return []Drive{{Root: home, FreeGB: free, System: true}}
}
