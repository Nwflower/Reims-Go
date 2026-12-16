//go:build linux

package packetbridge

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

// ListAdapters enumerates Linux NICs. The interface name is used as the stable
// GUID because it is what iproute2 and /sys expose.
func ListAdapters(context.Context) ([]Adapter, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("list network interfaces: %w", err)
	}
	out := make([]Adapter, 0, len(interfaces))
	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		status := "Down"
		if iface.Flags&net.FlagUp != 0 {
			status = "Up"
		}
		wireless, _ := adapterIsWireless(iface.Index)
		out = append(out, Adapter{
			Index:       iface.Index,
			GUID:        iface.Name,
			Name:        iface.Name,
			Description: linuxInterfaceDescription(iface.Name),
			Status:      status,
			Speed:       linuxInterfaceSpeed(iface.Name),
			Wireless:    wireless,
		})
	}
	return out, nil
}

func adapterIsWireless(index int) (bool, error) {
	iface, err := net.InterfaceByIndex(index)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(fmt.Sprintf("/sys/class/net/%s/wireless", iface.Name))
	return err == nil, nil
}

func resolveInterface(guid string, index int) (*adapterInterface, error) {
	var iface *net.Interface
	if index > 0 {
		found, err := net.InterfaceByIndex(index)
		if err != nil {
			return nil, err
		}
		iface = found
	} else if strings.TrimSpace(guid) != "" {
		found, err := net.InterfaceByName(strings.TrimSpace(guid))
		if err != nil {
			return nil, err
		}
		iface = found
	} else {
		return nil, fmt.Errorf("uplink not specified")
	}
	return &adapterInterface{Interface: iface, captureGUID: iface.Name}, nil
}

func linuxInterfaceDescription(name string) string {
	if raw, err := os.ReadFile(fmt.Sprintf("/sys/class/net/%s/ifalias", name)); err == nil {
		if desc := strings.TrimSpace(string(raw)); desc != "" {
			return desc
		}
	}
	if raw, err := os.ReadFile(fmt.Sprintf("/sys/class/net/%s/operstate", name)); err == nil {
		return strings.TrimSpace(string(raw))
	}
	return "Linux network interface"
}

func linuxInterfaceSpeed(name string) string {
	raw, err := os.ReadFile(fmt.Sprintf("/sys/class/net/%s/speed", name))
	if err != nil {
		return ""
	}
	 mbps, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || mbps <= 0 {
		return ""
	}
	if mbps >= 1000 {
		return fmt.Sprintf("%d Gbps", mbps/1000)
	}
	return fmt.Sprintf("%d Mbps", mbps)
}
