package reims

var captureProbe = newHelpProbe("set", "--capture")

// ReimsCTLAllowsSetCapture keeps the legacy option unless set --help
// successfully confirms that the runtime removed it.
func ReimsCTLAllowsSetCapture(binaryPath string, env []string) bool {
	ok, err := captureProbe.check(binaryPath, env)
	return err != nil || ok
}

func (c *Client) AllowsSetCapture() bool {
	return ReimsCTLAllowsSetCapture(c.Binary, c.Env)
}
