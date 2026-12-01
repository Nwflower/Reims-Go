//go:build !windows

package networkbridge

import (
	"context"

	"github.com/Nwflower/reims-go/internal/networkmsg"
)

func run(context.Context, Request, bool) (Report, error) {
	return Report{}, networkmsg.Error("native_windows_only", nil)
}
func HandleHelper([]string) bool { return false }
