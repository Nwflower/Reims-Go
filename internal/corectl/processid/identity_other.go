//go:build !windows && !linux && !darwin

package processid

import "errors"

func creationTime(uint32) (int64, error) { return 0, errors.ErrUnsupported }
