package applevz

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

const (
	minCPUs      = 2
	maxCPUs      = 64
	minMemoryMiB = 4096
	maxMemoryMiB = 1024 * 1024
	minDiskGiB   = 64
	maxDiskGiB   = 16 * 1024
)

var vmNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$`)

func validName(name string) bool { return vmNamePattern.MatchString(name) }

// vmConfig is the on-disk contract with the native runner. The restore path is
// passed to the installer only and is not saved once provisioning begins.
type vmConfig struct {
	Name      string `json:"name"`
	CPUs      int    `json:"cpu_count"`
	MemoryMiB int    `json:"memory_mib"`
	DiskGiB   int    `json:"disk_gib"`
}

func defaultConfig(name string) vmConfig {
	return vmConfig{Name: name, CPUs: 4, MemoryMiB: 8192, DiskGiB: 64}
}

func (*Driver) CreateSchema() *plugin.SettingsSchema { return createSchema(defaultConfig("")) }

func RecommendedSchema(cpus, memoryMiB int) *plugin.SettingsSchema {
	cfg := defaultConfig("")
	cfg.CPUs, cfg.MemoryMiB = cpus, memoryMiB
	return createSchema(cfg)
}

func createSchema(defaults vmConfig) *plugin.SettingsSchema {
	return &plugin.SettingsSchema{
		Order: []string{"restore_path", "cpus", "memory", "disk_size"},
		Properties: map[string]plugin.SettingProperty{
			"restore_path": {
				Type: "string", Title: plugin.LocalizedText{ZhCN: "macOS 恢复映像", EnUS: "macOS restore image"},
				Description: plugin.LocalizedText{ZhCN: "选择本机上的 .ipsw 文件", EnUS: "Choose a local .ipsw file"},
				Required:    true, FilePattern: "*.ipsw",
			},
			"cpus":   cpuProperty(defaults.CPUs),
			"memory": memoryProperty(formatMemory(defaults.MemoryMiB)),
			"disk_size": {
				Type: "string", Title: plugin.LocalizedText{ZhCN: "磁盘容量", EnUS: "Disk size"},
				Description: plugin.LocalizedText{ZhCN: "至少 64 GiB，例如 128G", EnUS: "At least 64 GiB, for example 128G"},
				Default:     fmt.Sprintf("%dG", defaults.DiskGiB),
			},
		},
	}
}

func (*Driver) SettingsSchema() *plugin.SettingsSchema {
	return &plugin.SettingsSchema{
		Scope: "vm", Order: []string{"cpus", "memory"},
		Properties: map[string]plugin.SettingProperty{
			"cpus": cpuProperty(nil), "memory": memoryProperty(nil),
		},
	}
}

func cpuProperty(value any) plugin.SettingProperty {
	lo, hi := float64(minCPUs), float64(maxCPUs)
	return plugin.SettingProperty{
		Type: "integer", Title: plugin.LocalizedText{ZhCN: "虚拟处理器", EnUS: "Virtual CPUs"},
		Default: value, Minimum: &lo, Maximum: &hi, Effect: "next_start",
	}
}

func memoryProperty(value any) plugin.SettingProperty {
	return plugin.SettingProperty{
		Type: "string", Title: plugin.LocalizedText{ZhCN: "内存", EnUS: "Memory"},
		Description: plugin.LocalizedText{ZhCN: "使用 G 或 M，例如 8G 或 8192M", EnUS: "Use G or M, for example 8G or 8192M"},
		Default:     value, Effect: "next_start",
	}
}

func (d *Driver) ValidateCreate(ctx context.Context, req driver.CreateRequest) []driver.ValidationIssue {
	_, _, issues := d.createConfig(ctx, req)
	return issues
}

func (d *Driver) createConfig(ctx context.Context, req driver.CreateRequest) (vmConfig, string, []driver.ValidationIssue) {
	cfg := defaultConfig(req.Name)
	if err := ctx.Err(); err != nil {
		return cfg, "", []driver.ValidationIssue{issue("", err)}
	}
	var issues []driver.ValidationIssue
	if req.DriverID != "" && req.DriverID != ID {
		issues = append(issues, issue("driver_id", fmt.Errorf("incorrect driver %q", req.DriverID)))
	}
	if !validName(cfg.Name) {
		issues = append(issues, issue("name", fmt.Errorf("the VM name must contain 1–63 letters, digits, dots, underscores or hyphens and start with a letter or digit")))
	}
	if req.Dir != "" {
		issues = append(issues, issue("dir", fmt.Errorf("Apple virtual machines must be created in the driver data folder")))
	}
	issues = append(issues, cfg.apply(req.Options, true)...)
	restore, err := restorePath(req.Options["restore_path"])
	if err != nil {
		issues = append(issues, issue("restore_path", err))
	}
	return cfg, restore, issues
}

func (cfg *vmConfig) apply(changes map[string]any, creating bool) []driver.ValidationIssue {
	var issues []driver.ValidationIssue
	for _, field := range slices.Sorted(maps.Keys(changes)) {
		value := changes[field]
		var err error
		switch field {
		case "cpus":
			cfg.CPUs, err = parseQuantity(value, "", minCPUs, maxCPUs)
		case "memory":
			cfg.MemoryMiB, err = parseQuantity(value, "MiB", minMemoryMiB, maxMemoryMiB)
		case "disk_size":
			if creating {
				cfg.DiskGiB, err = parseQuantity(value, "GiB", minDiskGiB, maxDiskGiB)
			} else {
				err = fmt.Errorf("disk size cannot be changed after installation")
			}
		case "restore_path":
			if !creating {
				err = fmt.Errorf("restore image cannot be changed after installation")
			}
		default:
			err = fmt.Errorf("setting %q is not supported by the Apple virtualization driver", field)
		}
		if err != nil {
			issues = append(issues, issue(field, err))
		}
	}
	return issues
}

func parseQuantity(value any, unit string, minimum, maximum int) (int, error) {
	factor := 1
	var n int64
	var err error
	switch typed := value.(type) {
	case int:
		n = int64(typed)
	case float64:
		if typed >= 0 && typed <= float64(maximum) && typed == float64(int64(typed)) {
			n = int64(typed)
		}
	case json.Number:
		n, err = typed.Int64()
	case string:
		text := strings.ToUpper(strings.TrimSpace(typed))
		if unit == "MiB" {
			switch {
			case strings.HasSuffix(text, "GIB"):
				text, factor = strings.TrimSuffix(text, "GIB"), 1024
			case strings.HasSuffix(text, "G"):
				text, factor = strings.TrimSuffix(text, "G"), 1024
			default:
				text = strings.TrimSuffix(strings.TrimSuffix(text, "MIB"), "M")
			}
		} else if unit == "GiB" {
			text = strings.TrimSuffix(strings.TrimSuffix(text, "GIB"), "G")
		}
		n, err = strconv.ParseInt(strings.TrimSpace(text), 10, 64)
	}
	if err != nil || n < 1 || n > int64(maximum/factor) || n*int64(factor) < int64(minimum) {
		message := fmt.Sprintf("enter a whole number from %d to %d", minimum, maximum)
		if unit != "" {
			message += " " + unit
		}
		return 0, fmt.Errorf("%s", message)
	}
	return int(n) * factor, nil
}

func restorePath(value any) (string, error) {
	path, _ := value.(string)
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), ".ipsw") {
		return "", fmt.Errorf("choose a local .ipsw file using its absolute path")
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("open macOS restore image: %w", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("open macOS restore image: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return "", fmt.Errorf("the macOS restore image must be a non-empty regular file")
	}
	return path, nil
}

func formatMemory(mib int) string {
	if mib%1024 == 0 {
		return fmt.Sprintf("%dG", mib/1024)
	}
	return fmt.Sprintf("%dM", mib)
}

func issue(field string, err error) driver.ValidationIssue {
	return driver.ValidationIssue{Field: field, Message: err.Error()}
}
