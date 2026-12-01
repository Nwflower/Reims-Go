//go:build !windows

package installguide

import "context"

func Run(context.Context, Guide) error { return nil }
