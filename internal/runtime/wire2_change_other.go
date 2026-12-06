//go:build !windows

package runtime

import "os"

func wire2ChangeTime(*os.File) int64 { return 0 }

func wire2Redirect(info os.FileInfo) bool { return info.Mode()&os.ModeSymlink != 0 }
