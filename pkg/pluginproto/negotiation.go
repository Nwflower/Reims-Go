package pluginproto

import "fmt"

// CheckPluginAPI accepts compatible peers within the same major version.
// Optional operations still require a negotiated feature.
func CheckPluginAPI(host, peer string) error {
	h, err := ParseSemVer(host)
	if err != nil {
		return err
	}
	p, err := ParseSemVer(peer)
	if err != nil || p.Major != h.Major {
		return fmt.Errorf("incompatible pluginApi %q (host %s)", peer, host)
	}
	return nil
}
