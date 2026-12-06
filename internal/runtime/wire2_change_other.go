//go:build !windows

package runtime

import "os"

func wire2ChangeTime(*os.File) int64 { return 0 }
