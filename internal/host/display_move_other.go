//go:build !windows

package host

func MoveProcessWindowToDisplay(pid uint32, displayName string, borderless bool) (bool, error) {
	return false, nil
}
