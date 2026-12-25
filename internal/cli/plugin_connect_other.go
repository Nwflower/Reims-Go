//go:build !windows && !unix

package cli

import "errors"

func pluginConnect([]string, string) error {
	return errors.New("plugin connect is available on desktop builds with local control")
}
