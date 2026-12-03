//go:build !windows

package cli

import "errors"

func pluginConnect([]string, string) error {
	return errors.New("plugin connect is available on Windows desktop builds")
}
