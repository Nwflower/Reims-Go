package reims

var startHeadlessProbe = newHelpProbe("start", "--headless")

// ReimsCTLSupportsStartHeadless reports whether `reims-ctl start --help`
// advertises `--headless`. Unlike legacy option probes, a failed probe returns
// false so older runtimes degrade cleanly instead of receiving an unknown flag.
func ReimsCTLSupportsStartHeadless(binaryPath string, env []string) bool {
	ok, err := startHeadlessProbe.check(binaryPath, env)
	return err == nil && ok
}

func (c *Client) SupportsStartHeadless() bool {
	return ReimsCTLSupportsStartHeadless(c.Binary, c.Env)
}
