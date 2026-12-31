package reims

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/pkg/helpprobe"
)

var startHeadlessProbe = helpprobe.New("start", "--headless", host.RunHidden)
var wirelessSetProbe = helpprobe.New("set", "--wireless", host.RunHidden)
var wifiBridgeProbe = helpprobe.New("set", WindowsWiFiBridgeAdapter, host.RunHidden)

// WindowsWiFiBridgeAdapter pins the radio to the same WLAN that Npcap uses.
const WindowsWiFiBridgeAdapter = "REIMS_CTL_WINDOWS_WIFI_BRIDGE_ADAPTER"

// ReimsCTLSupportsStartHeadless reports whether `reims-ctl start --help`
// advertises `--headless`. Unlike legacy option probes, a failed probe returns
// false so older runtimes degrade cleanly instead of receiving an unknown flag.
func ReimsCTLSupportsStartHeadless(binaryPath string, env []string) bool {
	ok, err := startHeadlessProbe.Check(binaryPath, env)
	return err == nil && ok
}

func (c *Client) SupportsStartHeadless() bool {
	return ReimsCTLSupportsStartHeadless(c.Binary, c.Env)
}

// SupportsNativeWiFi checks the selected runtime, including rollback builds
// which can ship alongside a newer QEMU in the same archive.
func (c *Client) SupportsNativeWiFi(ctx context.Context) bool {
	if runtime.GOOS != "windows" || c.qemuPath == "" {
		return false
	}
	ok, err := wirelessSetProbe.Check(c.Binary, c.Env)
	if err != nil || !ok {
		return false
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probe, c.qemuPath, "-device", "reims-wlan,help")
	host.HideConsole(cmd)
	cmd.Env = c.Env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return false
	}
	return advertisesNativeWiFi(string(out))
}

func advertisesNativeWiFi(output string) bool {
	for _, line := range strings.Split(output, "\n") {
		key, radio, ok := strings.Cut(strings.TrimSpace(line), "=")
		radio = strings.TrimSpace(radio)
		if ok && (key == "radio" || key == "reims-wlan.radio") &&
			(radio == "native-wifi" || strings.HasSuffix(radio, ": native-wifi")) {
			return true
		}
	}
	return false
}

func (c *Client) SupportsNativeWiFiBridge(ctx context.Context) bool {
	if !c.wifiBridge || !c.SupportsNativeWiFi(ctx) {
		return false
	}
	ok, err := wifiBridgeProbe.Check(c.Binary, c.Env)
	return err == nil && ok
}
