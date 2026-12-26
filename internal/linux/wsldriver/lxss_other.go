//go:build !windows

package wsldriver

import "context"

type noopLxssInspector struct{}

func (noopLxssInspector) Inspect(context.Context) (map[string]LxssEntry, error) {
	return nil, nil
}

func defaultLxssInspector() LxssInspector {
	return noopLxssInspector{}
}
