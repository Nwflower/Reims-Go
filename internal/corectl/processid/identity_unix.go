//go:build !windows && !linux

package processid

import "errors"

func alive(id Identity) (bool, error) {
	if id.PID > 1<<31-1 {
		return false, errors.New("invalid Unix PID")
	}
	ct, err := creationTime(id.PID)
	return ct == id.CreateTime100ns, err
}
