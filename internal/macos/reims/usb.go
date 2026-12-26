package reims

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
)

// reims-vgpu 5f9b7b0, cli.rs usb_line. A check mark means the device
// is selected in the VM configuration, not that live QMP hotplug succeeded.
type USBDevice struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Notes     string `json:"notes"`
	Selected  bool   `json:"selected"`
	Ambiguous bool   `json:"ambiguous"`
}

type USBStatus struct {
	Devices []USBDevice `json:"devices"`
	Message string      `json:"message"`
}

var usbLine = regexp.MustCompile(`^\s*[0-9]+\. \[([x ])\] (.+)  \[([a-fA-F0-9]{4}:[a-fA-F0-9]{4})\](?:  (.*))?$`)

func parseUSBStatus(output string) USBStatus {
	var result USBStatus
	count := map[string]int{}
	var notes []string
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		match := usbLine.FindStringSubmatch(line)
		if match == nil {
			if line != "" && !strings.HasPrefix(line, "Give ") {
				notes = append(notes, line)
			}
			continue
		}
		id := strings.ToLower(match[3])
		count[id]++
		result.Devices = append(result.Devices, USBDevice{ID: id, Selected: match[1] == "x", Name: match[2], Notes: match[4]})
	}
	for i, d := range result.Devices {
		result.Devices[i].Ambiguous = count[d.ID] > 1
	}
	result.Message = strings.Join(notes, "\n")
	return result
}

func (c *Client) usbStatus(ctx context.Context, args ...string) (USBStatus, error) {
	var out, stderr bytes.Buffer
	if err := c.runWithEnv(ctx, "NO_COLOR=1", &out, &stderr, append([]string{"usb"}, args...)...); err != nil {
		return USBStatus{}, fmt.Errorf("reims-ctl usb: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return parseUSBStatus(out.String()), nil
}

func (c *Client) ListUSB(ctx context.Context, name string) (USBStatus, error) {
	// Older builds also have an "usb" command, but only for Linux hosts.
	var help bytes.Buffer
	err := c.runWithEnv(ctx, "NO_COLOR=1", &help, &help, "usb", "--help")
	if err != nil || !strings.Contains(help.String(), "--add ") || !strings.Contains(help.String(), "--remove ") ||
		(host.Platform().WindowsRuntime && !strings.Contains(help.String(), "Windows")) {
		return USBStatus{}, errors.New(i18n.T(c.Locale, "devices.unsupported", "USB"))
	}
	return c.usbStatus(ctx, name)
}

func (c *Client) SetUSB(ctx context.Context, name, id string, selected bool) (USBStatus, error) {
	status, err := c.ListUSB(ctx, name)
	if err != nil {
		return USBStatus{}, err
	}
	// Never pass a display index, arbitrary device name or a stale selection
	// to ctl. Indices can change when another device is unplugged.
	for _, d := range status.Devices {
		if d.ID != id || d.Ambiguous || d.Selected == selected {
			continue
		}
		action := "--remove"
		if selected {
			if err := c.checkDeviceSupport(ctx, "usb-host"); err != nil {
				return USBStatus{}, err
			}
			action = "--add"
		}
		return c.usbStatus(ctx, name, action, d.ID)
	}
	return USBStatus{}, errors.New(i18n.T(c.Locale, "devices.changed"))
}
