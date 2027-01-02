//go:build !windows

package budget

// SetProcessMemoryPriorityNormal is a Windows-only best-effort tuning hook.
func SetProcessMemoryPriorityNormal(uint32) error { return nil }

// ReadDirNotContentIndexed validates VM-directory scope on all platforms and
// returns true off Windows.
func ReadDirNotContentIndexed(allowedRoot, dir string) (bool, error) {
	if _, err := validateOwnedVMDir(allowedRoot, dir); err != nil {
		return false, err
	}
	return true, nil
}

// ApplyDirNotContentIndexed validates VM-directory scope on all platforms and
// is a no-op off Windows.
func ApplyDirNotContentIndexed(allowedRoot, dir string) (bool, error) {
	if _, err := validateOwnedVMDir(allowedRoot, dir); err != nil {
		return false, err
	}
	return true, nil
}

// RestoreDirNotContentIndexed validates VM-directory scope on all platforms and
// is a no-op off Windows.
func RestoreDirNotContentIndexed(allowedRoot, dir string, _ bool) error {
	_, err := validateOwnedVMDir(allowedRoot, dir)
	return err
}
