// Package driverutil provides shared guest driver storage and option handling.
package driverutil

import (
	"errors"
	"fmt"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/plugin"
	"strconv"
	"strings"
)

func UniqueName(base string, existing []string) string {
	taken := make(map[string]bool, len(existing))
	for _, n := range existing {
		if t := strings.TrimSpace(n); t != "" {
			taken[strings.ToLower(t)] = true
		}
	}
	if !taken[strings.ToLower(base)] {
		return base
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !taken[strings.ToLower(cand)] {
			return cand
		}
	}
}

func StringOpt(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func IntOpt(m map[string]any, key string) (int, bool, error) {
	if m == nil {
		return 0, false, nil
	}
	raw, ok := m[key]
	if !ok || raw == nil {
		return 0, false, nil
	}
	switch v := raw.(type) {
	case int:
		return v, true, nil
	case int64:
		return int(v), true, nil
	case float64:
		if float64(int(v)) != v {
			return 0, true, errors.New("not an integer")
		}
		return int(v), true, nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, true, err
		}
		return n, true, nil
	default:
		return 0, true, errors.New("not an integer")
	}
}

func BoolOpt(m map[string]any, key string) (bool, bool, error) {
	if m == nil {
		return false, false, nil
	}
	raw, ok := m[key]
	if !ok || raw == nil {
		return false, false, nil
	}
	switch v := raw.(type) {
	case bool:
		return v, true, nil
	case string:
		b, err := strconv.ParseBool(strings.TrimSpace(v))
		if err != nil {
			return false, true, err
		}
		return b, true, nil
	default:
		return false, true, errors.New("not a boolean")
	}
}

func UpdateVM[T any](req driver.SetRequest, issues []driver.ValidationIssue, find func(string) (T, string, error), filename string, apply func(*T)) error {
	if len(issues) > 0 {
		return errors.New(issues[0].Message)
	}
	cfg, dir, err := find(req.Name)
	if err != nil {
		return err
	}
	apply(&cfg)
	return driver.WriteVMRecord(dir, filename, cfg)
}

func ApplyResources(changes map[string]any, cpus, memory *int) {
	if v, ok, _ := IntOpt(changes, "cpus"); ok {
		*cpus = v
	}
	if v, ok, _ := IntOpt(changes, "memory_mib"); ok {
		*memory = v
	}
}

func ValidateName(name string) []driver.ValidationIssue {
	if strings.TrimSpace(name) == "" {
		return []driver.ValidationIssue{{Field: "name", Code: "required", Message: "VM name is required"}}
	}
	return nil
}

func WHPXReadiness(rep host.Report, hasMockLauncher bool) (bool, string) {
	switch rep.WHPX {
	case host.WHPXReady:
		return true, ""
	case "":
		if hasMockLauncher {
			return true, ""
		}
		return false, "Windows Hypervisor Platform (WHPX) status is unavailable"
	default:
		return false, fmt.Sprintf("Windows Hypervisor Platform (WHPX) is not ready (state: %s)", rep.WHPX)
	}
}

func CPUProperty(minimum, maximum, initial int) plugin.SettingProperty {
	return resourceProperty(plugin.LocalizedText{ZhCN: "处理器核心数", EnUS: "vCPUs"}, minimum, maximum, initial)
}
func MemoryProperty(minimum, maximum, initial int) plugin.SettingProperty {
	return resourceProperty(plugin.LocalizedText{ZhCN: "内存 (MiB)", EnUS: "Memory (MiB)"}, minimum, maximum, initial)
}
func resourceProperty(title plugin.LocalizedText, minimum, maximum, initial int) plugin.SettingProperty {
	minValue, maxValue := float64(minimum), float64(maximum)
	p := plugin.SettingProperty{Type: "integer", Title: title, Minimum: &minValue, Maximum: &maxValue, Scope: "vm"}
	if initial > 0 {
		p.Default = initial
	} else {
		p.Effect = "next_start"
	}
	return p
}

func DistroProperty(title string, create bool) plugin.SettingProperty {
	p := plugin.SettingProperty{
		Type: "string", Title: plugin.LocalizedText{ZhCN: title, EnUS: "Distribution"},
		Enum: []string{"ubuntu", "debian", "alpine", "fedora", "custom"},
		EnumLabels: []plugin.LocalizedText{
			{ZhCN: "Ubuntu", EnUS: "Ubuntu"},
			{ZhCN: "Debian", EnUS: "Debian"},
			{ZhCN: "Alpine Linux", EnUS: "Alpine Linux"},
			{ZhCN: "Fedora", EnUS: "Fedora"},
			{ZhCN: "自定义 Linux", EnUS: "Custom Linux"},
		},
		Scope: "vm",
	}
	if create {
		p.Default = "ubuntu"
	} else {
		p.Effect = "immediate"
	}
	return p
}
