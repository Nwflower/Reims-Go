package launch

import (
	"fmt"
	"regexp"
	"strconv"
)

// PortForward is a loopback-only user-network rule. The host owns all QEMU syntax.
type PortForward struct {
	GuestPort   int    `json:"guestPort"`
	HostPort    int    `json:"hostPort"`
	Protocol    string `json:"protocol,omitempty"`
	HostAddress string `json:"hostAddress,omitempty"`
}

func (p PortForward) Validate() error {
	if (p.Protocol != "" && p.Protocol != "tcp" && p.Protocol != "udp") ||
		(p.HostAddress != "" && p.HostAddress != "127.0.0.1") ||
		p.HostPort < 1 || p.HostPort > 65535 || p.GuestPort < 1 || p.GuestPort > 65535 {
		return fmt.Errorf("invalid loopback port forward %+v", p)
	}
	return nil
}

func (p PortForward) fragment() (ArgFragment, error) {
	proto := p.Protocol
	if proto == "" {
		proto = "tcp"
	}
	if err := p.Validate(); err != nil {
		return ArgFragment{}, err
	}
	id := fmt.Sprintf("reims-fwd-%s-%d", proto, p.HostPort)
	netdev := fmt.Sprintf("user,id=%s,hostfwd=%s:127.0.0.1:%d-:%d", id, proto, p.HostPort, p.GuestPort)
	return ArgFragment{Key: id, Tokens: []string{"-netdev", netdev, "-device", "virtio-net-pci,netdev=" + id}}, nil
}

// Closed grammars avoid interpreting arbitrary QEMU key/value or JSON options.
var externalValues = map[string]*regexp.Regexp{
	"-machine":  regexp.MustCompile("^(kernel-irqchip=(on|off|split)|hpet=(on|off))$"),
	"-device":   regexp.MustCompile("^(usb-tablet|usb-kbd|usb-mouse|virtio-rng-pci|virtio-net-pci)(,(id|bus|netdev)=[a-zA-Z0-9_.-]+)*$"),
	"-audiodev": regexp.MustCompile("^(none|dsound|coreaudio|alsa|pa|sdl|wasapi),id=[a-zA-Z0-9_.-]+$"),
	"-rtc":      regexp.MustCompile("^base=(utc|localtime)(,clock=(host|rt|vm))?(,driftfix=(slew|none))?$"),
	"-display":  regexp.MustCompile("^(none|gtk|sdl|cocoa)(,gl=(on|off))?$"),
	"-netdev":   regexp.MustCompile(`^user,id=[a-zA-Z0-9_.-]+(,hostfwd=(tcp|udp):127\.0\.0\.1:([0-9]{1,5})-:([0-9]{1,5}))?$`),
}

func validateExternalValue(option, value string) error {
	if re := externalValues[option]; re != nil {
		if m := re.FindStringSubmatch(value); m != nil {
			if option == "-netdev" && m[1] != "" {
				host, _ := strconv.Atoi(m[3])
				guest, _ := strconv.Atoi(m[4])
				return (PortForward{HostPort: host, GuestPort: guest}).Validate()
			}
			return nil
		}
	}
	return fmt.Errorf("disallowed plugin QEMU value for %s: %q", option, value)
}
