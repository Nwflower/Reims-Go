package vmmdriver

import (
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"
)

// PortForward represents one dynamically assigned host-to-guest port forward
// reported by reims-vmm in its ready event or forward.list response.
type PortForward struct {
	Host      string `json:"host,omitempty"`
	HostPort  int    `json:"host_port"`
	GuestPort int    `json:"guest_port"`
	Proto     string `json:"proto,omitempty"`
}

// UnmarshalJSON parses both structured forward objects and compact strings
// such as "127.0.0.1:54321:22" or "127.0.0.1:54321->22".
func (pf *PortForward) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var spec string
		if err := json.Unmarshal(data, &spec); err != nil {
			return err
		}
		parsed, err := parseForwardSpec(spec)
		if err != nil {
			return err
		}
		*pf = parsed
		return nil
	}
	var obj struct {
		Host       string `json:"host"`
		Listen     string `json:"listen"`
		Bind       string `json:"bind"`
		HostPort   int    `json:"host_port"`
		LocalPort  int    `json:"local_port"`
		GuestPort  int    `json:"guest_port"`
		TargetPort int    `json:"target_port"`
		Guest      int    `json:"guest"`
		Proto      string `json:"proto"`
		Protocol   string `json:"protocol"`
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	host := strings.TrimSpace(obj.Host)
	hostPort := obj.HostPort
	if hostPort == 0 {
		hostPort = obj.LocalPort
	}
	if host != "" && hostPort == 0 {
		if h, pStr, err := net.SplitHostPort(host); err == nil {
			if p, err := strconv.Atoi(pStr); err == nil {
				host = h
				hostPort = p
			}
		}
	}
	if listen := strings.TrimSpace(firstNonEmpty(obj.Listen, obj.Bind)); listen != "" {
		if h, pStr, err := net.SplitHostPort(listen); err == nil {
			if host == "" {
				host = h
			}
			if hostPort == 0 {
				if p, err := strconv.Atoi(pStr); err == nil {
					hostPort = p
				}
			}
		} else if host == "" {
			host = listen
		}
	}
	guestPort := obj.GuestPort
	if guestPort == 0 {
		guestPort = obj.TargetPort
	}
	if guestPort == 0 {
		guestPort = obj.Guest
	}
	proto := strings.TrimSpace(firstNonEmpty(obj.Proto, obj.Protocol))
	if proto == "" {
		proto = "tcp"
	}
	if host == "" {
		host = "127.0.0.1"
	}
	*pf = PortForward{
		Host:      host,
		HostPort:  hostPort,
		GuestPort: guestPort,
		Proto:     proto,
	}
	return nil
}

func parseForwardSpec(spec string) (PortForward, error) {
	s := strings.TrimSpace(spec)
	if left, right, ok := strings.Cut(s, "->"); ok {
		h, pStr, err := net.SplitHostPort(strings.TrimSpace(left))
		if err != nil {
			return PortForward{}, fmt.Errorf("invalid port forward %q: %w", spec, err)
		}
		hp, err := strconv.Atoi(pStr)
		if err != nil {
			return PortForward{}, fmt.Errorf("invalid host port in %q: %w", spec, err)
		}
		gp, err := strconv.Atoi(strings.TrimSpace(right))
		if err != nil {
			return PortForward{}, fmt.Errorf("invalid guest port in %q: %w", spec, err)
		}
		return PortForward{Host: h, HostPort: hp, GuestPort: gp, Proto: "tcp"}, nil
	}
	lastColon := strings.LastIndex(s, ":")
	if lastColon <= 0 {
		return PortForward{}, fmt.Errorf("invalid port forward %q", spec)
	}
	gp, err := strconv.Atoi(strings.TrimSpace(s[lastColon+1:]))
	if err != nil {
		return PortForward{}, fmt.Errorf("invalid guest port in %q: %w", spec, err)
	}
	h, pStr, err := net.SplitHostPort(strings.TrimSpace(s[:lastColon]))
	if err != nil {
		return PortForward{}, fmt.Errorf("invalid host address in %q: %w", spec, err)
	}
	hp, err := strconv.Atoi(pStr)
	if err != nil {
		return PortForward{}, fmt.Errorf("invalid host port in %q: %w", spec, err)
	}
	return PortForward{Host: h, HostPort: hp, GuestPort: gp, Proto: "tcp"}, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
