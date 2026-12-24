package wsldriver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/plugin"
)

const (
	// DefaultDriverID is the default driver identifier when Options.DriverID is empty.
	// Sidecar packaging overrides this dynamically from plugin/initialize PluginID.
	DefaultDriverID = "wsl.driver"
	// VMRoot is the dedicated relative root under DataRoot for WSL instances
	// (isolated from legacy macOS VM directories).
	VMRoot = "vms/wsl"

	recordFilename = "wsl-vm.json"
)

// ErrUnmanagedDistro is returned when Delete or Set is attempted on a host WSL
// distribution that is not strictly owned by this driver (including default or
// system runtime distros such as docker-desktop / rancher-desktop).
var ErrUnmanagedDistro = errors.New("unmanaged host WSL distribution")

var (
	reDistroName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	reUnixUser   = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
)

// Options configures a WSL Driver instance.
type Options struct {
	DriverID     string
	DriverIDFunc func() string
	DataRoot     func() string
	Commander    Commander
	Lxss         LxssInspector
	WSLPath      string
	HostArch     string
}

// NewDriver constructs a WSL guest driver from opts.
func (o Options) NewDriver() *Driver {
	return &Driver{
		opts:       o,
		keepalives: make(map[string]func()),
	}
}

// vmRecord persists driver-owned metadata for a WSL distribution imported
// through this driver. Never named vm.toml.
type vmRecord struct {
	Name        string `json:"name"`
	DriverID    string `json:"driver_id"`
	LxssGUID    string `json:"lxss_guid,omitempty"`
	BasePath    string `json:"base_path,omitempty"`
	Distro      string `json:"distro,omitempty"`
	Version     string `json:"version,omitempty"`
	Arch        string `json:"arch,omitempty"`
	RootFS      string `json:"rootfs,omitempty"`
	InstallDir  string `json:"install_dir,omitempty"`
	WSLVersion  int    `json:"wsl_version,omitempty"`
	DefaultUser string `json:"default_user,omitempty"`
	CreatedAt   string `json:"created_at,omitempty"`
}

// Driver implements driver.Driver and driver.CreatePlanProvider for Windows
// Subsystem for Linux (WSL).
type Driver struct {
	opts       Options
	mu         sync.Mutex
	keepalives map[string]func()
}

var (
	_ driver.Driver             = (*Driver)(nil)
	_ driver.CreatePlanProvider = (*Driver)(nil)
	_ driver.SnapshotDriver     = (*Driver)(nil)
	_ driver.CloneDriver        = (*Driver)(nil)
	_ driver.CloneResultDriver  = (*Driver)(nil)
)

func (d *Driver) ID() string {
	if id := strings.TrimSpace(d.opts.DriverID); id != "" {
		return id
	}
	if d.opts.DriverIDFunc != nil {
		if id := strings.TrimSpace(d.opts.DriverIDFunc()); id != "" {
			return id
		}
	}
	return DefaultDriverID
}

func (d *Driver) DisplayName() plugin.LocalizedText {
	return plugin.LocalizedText{ZhCN: "Linux (WSL)", EnUS: "Linux (WSL)"}
}

func (d *Driver) RuntimeKind() string     { return "external" }
func (d *Driver) RuntimeAPIRange() string { return "" }

func (d *Driver) Capabilities() []string {
	return []string{
		driver.CapHosted,
		driver.CapConsole,
		driver.CapCreatePlan,
		driver.CapSnapshot,
		driver.CapCowClone,
	}
}

func (d *Driver) CreateSchema() *plugin.SettingsSchema {
	minVer := 1.0
	maxVer := 2.0
	return &plugin.SettingsSchema{
		Title: plugin.LocalizedText{ZhCN: "创建 WSL Linux 实例", EnUS: "Create WSL Linux Instance"},
		Scope: "vm",
		Order: []string{"rootfs_path", "distro", "wsl_version", "default_user"},
		Properties: map[string]plugin.SettingProperty{
			"rootfs_path": {
				Type:        "string",
				FilePattern: "*.tar.gz;*.tar.xz;*.tar;*.wsl",
				Title:       plugin.LocalizedText{ZhCN: "Linux 根文件系统镜像", EnUS: "Linux RootFS Archive"},
				Description: plugin.LocalizedText{
					ZhCN: "官方上游根文件系统压缩包（.tar.gz、.tar.xz、.tar 或 .wsl）",
					EnUS: "Official upstream rootfs archive (.tar.gz, .tar.xz, .tar, or .wsl)",
				},
				Required: true,
				Scope:    "vm",
			},
			"distro": {
				Type:    "string",
				Title:   plugin.LocalizedText{ZhCN: "发行版类型", EnUS: "Distribution"},
				Default: "ubuntu",
				Enum:    []string{"ubuntu", "debian", "alpine", "fedora", "custom"},
				EnumLabels: []plugin.LocalizedText{
					{ZhCN: "Ubuntu", EnUS: "Ubuntu"},
					{ZhCN: "Debian", EnUS: "Debian"},
					{ZhCN: "Alpine Linux", EnUS: "Alpine Linux"},
					{ZhCN: "Fedora", EnUS: "Fedora"},
					{ZhCN: "自定义 Linux", EnUS: "Custom Linux"},
				},
				Scope: "vm",
			},
			"wsl_version": {
				Type:        "integer",
				Title:       plugin.LocalizedText{ZhCN: "WSL 版本", EnUS: "WSL Version"},
				Description: plugin.LocalizedText{ZhCN: "推荐使用 WSL 2（完整 Linux 内核）", EnUS: "WSL 2 is recommended for full Linux kernel support"},
				Default:     2,
				Minimum:     &minVer,
				Maximum:     &maxVer,
				Scope:       "vm",
			},
			"default_user": {
				Type:        "string",
				Title:       plugin.LocalizedText{ZhCN: "默认用户（可选）", EnUS: "Default User (Optional)"},
				Description: plugin.LocalizedText{ZhCN: "记录用于终端会话参考的 Linux 用户名", EnUS: "Optional Linux username recorded for session reference"},
				Scope:       "vm",
			},
		},
	}
}

func (d *Driver) SettingsSchema() *plugin.SettingsSchema {
	return &plugin.SettingsSchema{
		Title: plugin.LocalizedText{ZhCN: "WSL 实例设置", EnUS: "WSL Instance Settings"},
		Scope: "vm",
		Order: []string{"distro", "default_user"},
		Properties: map[string]plugin.SettingProperty{
			"distro": {
				Type:  "string",
				Title: plugin.LocalizedText{ZhCN: "发行版类型", EnUS: "Distribution"},
				Enum:  []string{"ubuntu", "debian", "alpine", "fedora", "custom"},
				EnumLabels: []plugin.LocalizedText{
					{ZhCN: "Ubuntu", EnUS: "Ubuntu"},
					{ZhCN: "Debian", EnUS: "Debian"},
					{ZhCN: "Alpine Linux", EnUS: "Alpine Linux"},
					{ZhCN: "Fedora", EnUS: "Fedora"},
					{ZhCN: "自定义 Linux", EnUS: "Custom Linux"},
				},
				Effect: "immediate",
				Scope:  "vm",
			},
			"default_user": {
				Type:   "string",
				Title:  plugin.LocalizedText{ZhCN: "默认用户", EnUS: "Default User"},
				Effect: "next_start",
				Scope:  "vm",
			},
		},
	}
}

// Close releases any hidden keepalive child processes tracked by this driver.
func (d *Driver) Close() {
	d.mu.Lock()
	stops := make([]func(), 0, len(d.keepalives))
	for k, stop := range d.keepalives {
		if stop != nil {
			stops = append(stops, stop)
		}
		delete(d.keepalives, k)
	}
	d.mu.Unlock()
	for _, stop := range stops {
		stop()
	}
}

func (d *Driver) commander() Commander {
	if d.opts.Commander != nil {
		return d.opts.Commander
	}
	exe := strings.TrimSpace(d.opts.WSLPath)
	if exe == "" {
		if st := host.ProbeWSL(); st != nil && st.ExePath != "" {
			exe = st.ExePath
		}
	}
	return execCommander{exe: exe}
}

func (d *Driver) lxssInspector() LxssInspector {
	if d.opts.Lxss != nil {
		return d.opts.Lxss
	}
	return defaultLxssInspector()
}

func (d *Driver) dataRoot() string {
	if d.opts.DataRoot == nil {
		return ""
	}
	return strings.TrimSpace(d.opts.DataRoot())
}

func (d *Driver) vmsRoot() string {
	root := d.dataRoot()
	if root == "" {
		return ""
	}
	return filepath.Join(root, filepath.FromSlash(VMRoot))
}

func (d *Driver) guestArch() string {
	if a := strings.TrimSpace(d.opts.HostArch); a != "" {
		return a
	}
	return runtime.GOARCH
}

// Inventory lists managed WSL distributions directly from disk under dataRoot
// without invoking wsl.exe.
func (d *Driver) Inventory(dataRoot string) ([]driver.VMInfo, error) {
	root := strings.TrimSpace(dataRoot)
	if root == "" {
		return nil, nil
	}
	vmsDir := filepath.Join(root, filepath.FromSlash(VMRoot))
	entries, err := os.ReadDir(vmsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []driver.VMInfo
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		vmDir := filepath.Join(vmsDir, entry.Name())
		if !d.isOwnedDir(vmDir) {
			continue
		}
		rec := d.readRecord(vmDir, entry.Name())
		out = append(out, driver.VMInfo{
			Name:      rec.Name,
			DriverID:  d.ID(),
			Directory: vmDir,
			GuestOS: &driver.GuestOSInfo{
				Family:  driver.GuestFamilyLinux,
				Distro:  rec.Distro,
				Version: rec.Version,
				Arch:    rec.Arch,
			},
		})
	}
	return out, nil
}

// List enumerates both managed WSL distributions and pre-existing unmanaged
// host WSL distributions in read-only mode.
func (d *Driver) List(ctx context.Context) ([]driver.VMInfo, error) {
	entries, err := d.listEntries(ctx)
	if err != nil {
		return nil, err
	}
	lxssMap, _ := d.lxssInspector().Inspect(ctx)
	managedByName := d.loadManagedRecords()
	out := make([]driver.VMInfo, 0, len(entries))
	for _, e := range entries {
		key := strings.ToLower(e.Name)
		rec, hasRec := managedByName[key]
		lx, hasLxss := lxssMap[key]
		isManaged := hasRec && d.verifyManagedOwnership(e, rec, lx, hasLxss)
		out = append(out, d.buildVMInfo(e, rec, lx, hasLxss, isManaged))
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

func (d *Driver) listEntries(ctx context.Context) ([]DistroEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	outBytes, errBytes, err := d.commander().Run(ctx, "--list", "--verbose")
	decodedOut := decodeWSLOutput(outBytes)
	decodedErr := decodeWSLOutput(errBytes)
	if err != nil {
		combined := strings.ToLower(decodedOut + "\n" + decodedErr)
		if strings.Contains(combined, "no installed distributions") ||
			strings.Contains(combined, "没有已安装的分发") {
			return nil, nil
		}
		msg := strings.TrimSpace(decodedErr)
		if msg == "" {
			msg = strings.TrimSpace(decodedOut)
		}
		if msg != "" {
			return nil, fmt.Errorf("wsl --list --verbose: %s: %w", msg, err)
		}
		return nil, fmt.Errorf("wsl --list --verbose: %w", err)
	}
	return parseListVerbose(decodedOut), nil
}

// Show returns detailed information for a single WSL distribution by name.
func (d *Driver) Show(ctx context.Context, name string) (driver.VMInfo, error) {
	if err := ctx.Err(); err != nil {
		return driver.VMInfo{}, err
	}
	target := strings.TrimSpace(name)
	if target == "" {
		return driver.VMInfo{}, errors.New("WSL distribution name is required")
	}
	vms, err := d.List(ctx)
	if err != nil {
		return driver.VMInfo{}, err
	}
	var foldedMatch *driver.VMInfo
	for i := range vms {
		if vms[i].Name == target {
			return vms[i], nil
		}
		if foldedMatch == nil && strings.EqualFold(vms[i].Name, target) {
			foldedMatch = &vms[i]
		}
	}
	if foldedMatch != nil {
		return *foldedMatch, nil
	}
	return driver.VMInfo{}, fmt.Errorf("WSL distribution %q not found", name)
}

func (d *Driver) ValidateCreate(_ context.Context, req driver.CreateRequest) []driver.ValidationIssue {
	var issues []driver.ValidationIssue
	name := strings.TrimSpace(req.Name)
	if name == "" {
		issues = append(issues, driver.ValidationIssue{
			Field:   "name",
			Code:    "required",
			Message: "WSL distribution name is required",
		})
	} else if !reDistroName.MatchString(name) {
		issues = append(issues, driver.ValidationIssue{
			Field:   "name",
			Code:    "invalid_format",
			Message: fmt.Sprintf("invalid WSL distribution name %q (use letters, digits, '.', '_', '-')", name),
		})
	} else if isHardDeniedDistroName(name) {
		issues = append(issues, driver.ValidationIssue{
			Field:   "name",
			Code:    "reserved_name",
			Message: fmt.Sprintf("WSL distribution name %q is reserved for system container runtimes", name),
		})
	}

	rootfs := firstNonEmpty(stringOpt(req.Options, "rootfs_path"), stringOpt(req.Options, "rootfs"))
	if rootfs == "" {
		issues = append(issues, driver.ValidationIssue{
			Field:   "rootfs_path",
			Code:    "required",
			Message: "rootfs_path is required to import a WSL Linux distribution",
		})
	} else {
		info, err := os.Stat(rootfs)
		if err != nil || info.IsDir() {
			issues = append(issues, driver.ValidationIssue{
				Field:   "rootfs_path",
				Code:    "not_found",
				Message: fmt.Sprintf("rootfs archive %q does not exist or is a directory", rootfs),
			})
		}
	}

	if ver, ok, err := intOpt(req.Options, "wsl_version"); err != nil {
		issues = append(issues, driver.ValidationIssue{
			Field:   "wsl_version",
			Code:    "invalid_type",
			Message: "wsl_version must be 1 or 2",
		})
	} else if ok && ver != 1 && ver != 2 {
		issues = append(issues, driver.ValidationIssue{
			Field:   "wsl_version",
			Code:    "out_of_range",
			Message: "wsl_version must be 1 or 2",
		})
	}

	if user := stringOpt(req.Options, "default_user"); user != "" && !reUnixUser.MatchString(user) {
		issues = append(issues, driver.ValidationIssue{
			Field:   "default_user",
			Code:    "invalid_format",
			Message: fmt.Sprintf("invalid Linux username %q", user),
		})
	}
	return issues
}

func (d *Driver) Create(ctx context.Context, req driver.CreateRequest, stdout, stderr io.Writer) error {
	if issues := d.ValidateCreate(ctx, req); len(issues) > 0 {
		return errors.New(issues[0].Message)
	}
	name := strings.TrimSpace(req.Name)
	existing, err := d.List(ctx)
	if err != nil {
		return err
	}
	for _, vm := range existing {
		if strings.EqualFold(vm.Name, name) {
			return fmt.Errorf("WSL distribution %q already exists", name)
		}
	}

	vmsRoot := d.vmsRoot()
	installDir := strings.TrimSpace(req.Dir)
	if installDir == "" {
		if vmsRoot == "" {
			return errors.New("data root is not configured")
		}
		installDir = filepath.Join(vmsRoot, name)
	} else {
		installDir = filepath.Clean(installDir)
		if vmsRoot != "" && !isPathWithinRoot(installDir, vmsRoot) {
			return fmt.Errorf("WSL install directory %q must reside inside %q", installDir, vmsRoot)
		}
	}

	_, statBeforeErr := os.Stat(installDir)
	createdDir := errors.Is(statBeforeErr, os.ErrNotExist)
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		return fmt.Errorf("create WSL install directory: %w", err)
	}

	rootfsPath := firstNonEmpty(stringOpt(req.Options, "rootfs_path"), stringOpt(req.Options, "rootfs"))
	wslVer := 2
	if v, ok, _ := intOpt(req.Options, "wsl_version"); ok {
		wslVer = v
	}

	outBytes, errBytes, runErr := d.commander().Run(
		ctx,
		"--import", name, installDir, rootfsPath,
		"--version", strconv.Itoa(wslVer),
	)
	writeDecoded(stdout, outBytes)
	writeDecoded(stderr, errBytes)
	if runErr != nil {
		if createdDir {
			_ = os.RemoveAll(installDir)
		}
		return formatWSLError("wsl --import", outBytes, errBytes, runErr)
	}

	rollbackImported := func(cause error) error {
		_, uErrOut, uErr := d.commander().Run(context.Background(), "--unregister", name)
		var rmErr error
		if createdDir {
			rmErr = os.RemoveAll(installDir)
		}
		if uErr != nil {
			return fmt.Errorf("%w (rollback wsl --unregister %s failed: %v %s)", cause, name, uErr, strings.TrimSpace(decodeWSLOutput(uErrOut)))
		}
		if rmErr != nil {
			return fmt.Errorf("%w (rollback remove %s failed: %v)", cause, installDir, rmErr)
		}
		return cause
	}

	if err := driver.WriteOwnerDriver(installDir, d.ID()); err != nil {
		return rollbackImported(fmt.Errorf("write WSL ownership marker: %w", err))
	}

	lxssGUID := ""
	basePath := normalizeLxssPath(installDir)
	if lxssMap, lxErr := d.lxssInspector().Inspect(ctx); lxErr == nil {
		if lx, ok := lxssMap[strings.ToLower(name)]; ok {
			lxssGUID = lx.GUID
			if lx.BasePath != "" {
				basePath = lx.BasePath
			}
		}
	}

	distroSlug := stringOpt(req.Options, "distro")
	if distroSlug == "" {
		distroSlug = inferDistroFromName(name)
	}
	rec := vmRecord{
		Name:        name,
		DriverID:    d.ID(),
		LxssGUID:    lxssGUID,
		BasePath:    basePath,
		Distro:      distroSlug,
		Arch:        d.guestArch(),
		RootFS:      rootfsPath,
		InstallDir:  installDir,
		WSLVersion:  wslVer,
		DefaultUser: stringOpt(req.Options, "default_user"),
		CreatedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	if err := driver.WriteVMRecord(installDir, recordFilename, rec); err != nil {
		return rollbackImported(fmt.Errorf("write WSL metadata record: %w", err))
	}
	if rec.DefaultUser != "" {
		if err := d.bootstrapDefaultUser(ctx, name, rec.DefaultUser, stdout, stderr); err != nil {
			return rollbackImported(err)
		}
	}
	return nil
}

func (d *Driver) ValidateSet(_ context.Context, req driver.SetRequest) []driver.ValidationIssue {
	var issues []driver.ValidationIssue
	if strings.TrimSpace(req.Name) == "" {
		issues = append(issues, driver.ValidationIssue{
			Field:   "name",
			Code:    "required",
			Message: "WSL distribution name is required",
		})
	}
	for k := range req.Changes {
		switch k {
		case "distro":
			if stringOpt(req.Changes, k) == "" {
				issues = append(issues, driver.ValidationIssue{
					Field:   "distro",
					Code:    "invalid_value",
					Message: "distro must be a non-empty string",
				})
			}
		case "default_user":
			val := stringOpt(req.Changes, k)
			if val != "" && !reUnixUser.MatchString(val) {
				issues = append(issues, driver.ValidationIssue{
					Field:   "default_user",
					Code:    "invalid_format",
					Message: fmt.Sprintf("invalid Linux username %q", val),
				})
			}
		default:
			issues = append(issues, driver.ValidationIssue{
				Field:   k,
				Code:    "unknown_field",
				Message: fmt.Sprintf("unsupported WSL setting %q", k),
			})
		}
	}
	return issues
}

func (d *Driver) Set(ctx context.Context, req driver.SetRequest, _, _ io.Writer) error {
	if issues := d.ValidateSet(ctx, req); len(issues) > 0 {
		return errors.New(issues[0].Message)
	}
	rec, vmDir, _, err := d.requireManagedTarget(ctx, req.Name)
	if err != nil {
		return err
	}
	if v, ok := req.Changes["distro"]; ok {
		if s, ok := v.(string); ok {
			rec.Distro = strings.TrimSpace(s)
		}
	}
	if v, ok := req.Changes["default_user"]; ok {
		if s, ok := v.(string); ok {
			rec.DefaultUser = strings.TrimSpace(s)
		}
	}
	return driver.WriteVMRecord(vmDir, recordFilename, rec)
}

// Start launches a hidden-console keepalive process (`wsl -d <name> --exec sleep infinity`)
// so WSL keeps the distro running until Stop is called.
func (d *Driver) Start(ctx context.Context, req driver.StartRequest) (driver.StartResult, error) {
	rec, _, liveEntry, err := d.requireManagedTarget(ctx, req.Ref.Name)
	if err != nil {
		return driver.StartResult{}, err
	}
	if liveEntry == nil {
		return driver.StartResult{}, fmt.Errorf("WSL distribution %q is not registered in WSL", rec.Name)
	}
	exactName := liveEntry.Name
	key := strings.ToLower(exactName)
	d.mu.Lock()
	_, hasKeepalive := d.keepalives[key]
	d.mu.Unlock()
	if liveEntry.State == "running" && hasKeepalive {
		return driver.StartResult{}, nil
	}
	stop, runErr := d.commander().StartKeepalive(ctx, exactName)
	if runErr != nil {
		return driver.StartResult{}, fmt.Errorf("wsl start %s: %w", exactName, runErr)
	}
	d.mu.Lock()
	old := d.keepalives[key]
	d.keepalives[key] = stop
	d.mu.Unlock()
	if old != nil {
		old()
	}
	return driver.StartResult{}, nil
}

// Stop releases any tracked keepalive child and runs `wsl --terminate <name>`
// (never `wsl --shutdown`). Refuses unmanaged host WSL distributions.
func (d *Driver) Stop(ctx context.Context, name string, _ bool, stdout, stderr io.Writer) error {
	rec, _, liveEntry, err := d.requireManagedTarget(ctx, name)
	if err != nil {
		return err
	}
	if liveEntry == nil {
		return fmt.Errorf("WSL distribution %q is not registered in WSL", rec.Name)
	}
	exactName := liveEntry.Name
	d.stopKeepalive(exactName)
	if liveEntry.State == "stopped" {
		return nil
	}
	outBytes, errBytes, runErr := d.commander().Run(ctx, "--terminate", exactName)
	writeDecoded(stdout, outBytes)
	writeDecoded(stderr, errBytes)
	if runErr != nil {
		return formatWSLError("wsl --terminate", outBytes, errBytes, runErr)
	}
	return nil
}

// Delete unregisters ONLY WSL distributions that pass strict dual-proof
// ownership verification:
//  1. Not a hard-denied container runtime distro (docker-desktop*, rancher-desktop*)
//  2. Not the user's default WSL distro (*)
//  3. Valid owner marker and matching record inside <dataRoot>/vms/wsl/<name>
//  4. Matching live registration, Lxss GUID, and canonical BasePath inside <dataRoot>/vms/wsl
func (d *Driver) Delete(ctx context.Context, name string, keepFiles bool, stdout, stderr io.Writer) error {
	target := strings.TrimSpace(name)
	if target == "" {
		return errors.New("WSL distribution name is required")
	}
	if keepFiles {
		return errors.New("WSL delete with keepFiles=true is not supported because wsl --unregister permanently destroys distribution disk data")
	}
	rec, vmDir, liveEntry, err := d.requireManagedTarget(ctx, target)
	if err != nil {
		return err
	}
	exactName := rec.Name
	if liveEntry != nil {
		exactName = liveEntry.Name
	}
	d.stopKeepalive(exactName)

	if liveEntry != nil {
		if liveEntry.State != "stopped" {
			tOut, tErr, _ := d.commander().Run(ctx, "--terminate", exactName)
			writeDecoded(stdout, tOut)
			writeDecoded(stderr, tErr)
		}
		// Revalidate final target immediately before destructive unregister.
		_, _, rechecked, err := d.requireManagedTarget(ctx, exactName)
		if err != nil {
			return err
		}
		if rechecked != nil {
			if !strings.EqualFold(rechecked.Name, exactName) {
				return fmt.Errorf("%w: target name changed during delete (%q vs %q)", ErrUnmanagedDistro, exactName, rechecked.Name)
			}
			outBytes, errBytes, runErr := d.commander().Run(ctx, "--unregister", rechecked.Name)
			writeDecoded(stdout, outBytes)
			writeDecoded(stderr, errBytes)
			if runErr != nil {
				return formatWSLError("wsl --unregister", outBytes, errBytes, runErr)
			}
		}
	}

	if err := os.RemoveAll(vmDir); err != nil {
		return fmt.Errorf("remove managed WSL directory: %w", err)
	}
	return nil
}

func (d *Driver) stopKeepalive(name string) {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		return
	}
	d.mu.Lock()
	stop := d.keepalives[key]
	delete(d.keepalives, key)
	d.mu.Unlock()
	if stop != nil {
		stop()
	}
}
