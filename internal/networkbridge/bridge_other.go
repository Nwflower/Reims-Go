//go:build !windows

package networkbridge

import (
	"context"
	"fmt"
)

func run(context.Context, Request, bool) (Report, error) {
	return Report{}, fmt.Errorf("原生桥接仅支持 Windows")
}
func HandleHelper([]string) bool { return false }
