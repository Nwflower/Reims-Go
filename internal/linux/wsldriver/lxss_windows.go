//go:build windows

package wsldriver

import (
	"context"
	"strings"

	"golang.org/x/sys/windows/registry"
)

type windowsLxssInspector struct{}

// Inspect performs a strictly read-only walk of HKCU\Software\Microsoft\Windows\CurrentVersion\Lxss
// to map each registered WSL distribution to its canonical BasePath and Lxss GUID.
func (windowsLxssInspector) Inspect(ctx context.Context) (map[string]LxssEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Lxss`, registry.ENUMERATE_SUB_KEYS|registry.QUERY_VALUE)
	if err != nil {
		if err == registry.ErrNotExist {
			return nil, nil
		}
		return nil, err
	}
	defer root.Close()

	names, err := root.ReadSubKeyNames(-1)
	if err != nil {
		return nil, err
	}
	out := make(map[string]LxssEntry, len(names))
	for _, guid := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		sub, err := registry.OpenKey(root, guid, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		distroName, _, nameErr := sub.GetStringValue("DistributionName")
		basePath, _, _ := sub.GetStringValue("BasePath")
		ver, _, _ := sub.GetIntegerValue("Version")
		_ = sub.Close()
		if nameErr != nil || strings.TrimSpace(distroName) == "" {
			continue
		}
		out[strings.ToLower(strings.TrimSpace(distroName))] = LxssEntry{
			GUID:     strings.TrimSpace(guid),
			Name:     strings.TrimSpace(distroName),
			BasePath: normalizeLxssPath(basePath),
			Version:  int(ver),
		}
	}
	return out, nil
}

func defaultLxssInspector() LxssInspector {
	return windowsLxssInspector{}
}
