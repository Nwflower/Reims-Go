package datamigrate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/macos/fyrun"
	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/stambhadriver"
	"github.com/Nwflower/reims-go/internal/plugin"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

type metadataFields map[string]func(string) (string, error)

// PrepareRelocation updates references in the published copy before the data
// folder pointer changes. Only paths whose counterparts were copied move.
func PrepareRelocation(ctx context.Context, source string, target *config.Config) error {
	move := func(path string) string {
		rel, ok := config.RelativeDataPath(source, path)
		if !ok {
			return path
		}
		next := filepath.Join(target.DataRoot, rel)
		if _, err := os.Lstat(next); err == nil {
			return next
		}
		// Stopped VMs remove their sockets, but keep the endpoint in settings.
		if filepath.Ext(path) == ".sock" {
			if info, err := os.Stat(filepath.Dir(next)); err == nil && info.IsDir() {
				return next
			}
		}
		return path
	}
	target.DefaultGPU = move(target.DefaultGPU)
	var img relocationImageTool
	var fyRunErr error
	if rt.HostRuntimePlatform() == "windows-x86_64" {
		active, err := rt.ResolveForKind(target, rt.FyRunKind)
		if err == nil {
			err = active.CheckFyRunMacOS()
		}
		if err == nil {
			img = fyrun.ImgClient{Exe: active.ControlPath()}
			if err := prepareFyRunCopies(ctx, source, target, img, move); err != nil {
				return err
			}
		} else {
			fyRunErr = err
			targets, preErr := collectFyRunCopies(target, move)
			if preErr != nil {
				return preErr
			}
			if len(targets) > 0 {
				log.Printf("[datamigrate] FyRun macOS image tool unavailable (%v); falling back to legacy relocation path", fyRunErr)
			}
		}
	}
	wrapFallbackErr := func(err error) error {
		if err != nil && fyRunErr != nil {
			return fmt.Errorf("%w (FyRun macOS tool unavailable: %v)", err, fyRunErr)
		}
		return err
	}
	if err := reims.PrepareRelocatedVMs(ctx, source, target, move); err != nil {
		return wrapFallbackErr(err)
	}
	// A converted or cloned image may outlive the VM that created it.
	if err := filepath.WalkDir(target.ImagesDir(), func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			if path == target.ImagesDir() && errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if !entry.Type().IsRegular() || !strings.EqualFold(filepath.Ext(path), ".qcow2") {
			return nil
		}
		rel, err := filepath.Rel(target.DataRoot, path)
		if err != nil {
			return err
		}
		old := filepath.Join(source, rel)
		if img != nil {
			return rebaseFyRunChain(ctx, img, target.DataRoot, old, path, move)
		}
		return wrapFallbackErr(reims.RelocateBackingChain(ctx, target, old, path, move))
	}); err != nil {
		return err
	}
	plugins := plugin.NewPluginsLayout(target.DataRoot)
	pathField := func(s string) (string, error) { return move(s), nil }
	for _, path := range []string{plugins.StatePath(), plugins.StatePath() + ".bak"} {
		if err := relocateMetadata(path, true, metadataFields{"plugins/*/dev_path": pathField}); err != nil {
			return err
		}
	}
	if err := relocateMetadata(filepath.Join(plugins.Root, "materialized-secrets.json"), true, metadataFields{"entries/*/path": pathField}); err != nil {
		return err
	}
	if err := stambhadriver.RelocateProfiles(ctx, target, move); err != nil {
		return err
	}
	vms, err := reims.ListRegisteredVMs(target.DataRoot)
	if err != nil {
		return err
	}
	token := func(s string) (string, error) { return reims.RelocateArgToken(s, move), nil }
	extra := func(s string) (string, error) {
		args, err := reims.ShellArgs(s)
		if err != nil || !reims.RelocateArgs(args, move) {
			return s, err
		}
		return reims.JoinShellArgs(args), nil
	}
	for _, vm := range vms {
		_, copied := config.RelativeDataPath(target.DataRoot, vm.Directory)
		if err := relocateMetadata(filepath.Join(vm.Directory, guesttools.ConfigFileName), copied, metadataFields{"shared_dir": pathField, "management_out_sock": pathField, "management_in_sock": pathField}); err != nil {
			return err
		}
		if err := relocateMetadata(filepath.Join(vm.Directory, reims.NetworkRecordFile), copied, metadataFields{"socket_path": pathField, "previous_extra": extra}); err != nil {
			return err
		}
		if err := relocateMetadata(filepath.Join(vm.Directory, plugin.ArgLedgerFileName), copied, metadataFields{"owners/*/*/tokens/*": token}); err != nil {
			return err
		}
	}
	return nil
}

func relocateMetadata(path string, copied bool, fields metadataFields) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var doc map[string]any
	if !json.Valid(raw) {
		return fmt.Errorf("invalid JSON metadata: %s", path)
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&doc); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	changed := false
	for field, move := range fields {
		_, updated, err := relocateField(doc, strings.Split(field, "/"), move)
		if err != nil {
			return fmt.Errorf("relocate %s in %s: %w", field, path, err)
		}
		changed = changed || updated
	}
	if !changed {
		return nil
	}
	if !copied {
		return fmt.Errorf("external VM settings %s still use files in the old data folder", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	return atomicfile.WriteJSON(path, doc, info.Mode().Perm())
}

func relocateField(node any, keys []string, move func(string) (string, error)) (any, bool, error) {
	if len(keys) == 0 {
		if path, ok := node.(string); ok {
			next, err := move(path)
			return next, next != path, err
		}
		return node, false, nil
	}
	changed := false
	var firstErr error
	rewrite := func(value any) any {
		if firstErr != nil {
			return value
		}
		next, updated, err := relocateField(value, keys[1:], move)
		firstErr = err
		changed = changed || updated
		return next
	}
	switch n := node.(type) {
	case map[string]any:
		for k, v := range n {
			if keys[0] == "*" || keys[0] == k {
				n[k] = rewrite(v)
			}
		}
	case []any:
		if keys[0] == "*" {
			for i, v := range n {
				n[i] = rewrite(v)
			}
		}
	}
	return node, changed, firstErr
}

type relocationImageTool interface {
	Info(context.Context, string) (fyrun.ImageInfo, error)
	Rebase(context.Context, fyrun.ImgRebaseOptions) error
}

type fyRunCopyTarget struct {
	name string
	dir  string
	rel  string
	cfg  registry.VMConfig
}

func collectFyRunCopies(target *config.Config, move func(string) string) ([]fyRunCopyTarget, error) {
	if os.Getenv("REIMS_CTL_CONFIG_DIR") != "" || os.Getenv("REIMS_CTL_DATA_DIR") != "" {
		return nil, errors.New("clear REIMS_CTL_CONFIG_DIR and REIMS_CTL_DATA_DIR before moving the data folder")
	}
	store := registry.Store{Dir: registry.Dir(target.DataRoot)}
	entries, err := store.ListRegistered()
	if err != nil {
		return nil, err
	}
	manager := fyrun.Manager{}
	var targets []fyRunCopyTarget
	for _, vm := range entries {
		dir := move(vm.Dir)
		rel, copied := config.RelativeDataPath(target.DataRoot, dir)
		if !copied {
			continue
		}
		cfg, err := registry.ReadVMConfig(dir)
		if err != nil {
			return nil, err
		}
		if profile, _ := cfg["profile"].(string); profile != "" && profile != "q35-x86_64" {
			continue
		}
		state, err := registry.InspectLegacyState(dir)
		if err != nil {
			return nil, err
		}
		if state.ActivePID {
			return nil, registry.ErrActiveVM
		}
		if err := manager.CheckStopped(dir); err != nil {
			return nil, err
		}
		saved, err := manager.InspectSuspendState(dir)
		if err != nil {
			return nil, err
		}
		if saved != nil || state.Suspended() {
			return nil, registry.ErrSuspended
		}
		targets = append(targets, fyRunCopyTarget{name: vm.Name, dir: dir, rel: rel, cfg: cfg})
	}
	return targets, nil
}

// Rewrite native copies before the common registry/deferred-migration pass.
// Precheck all VMs before mutating any disk or config so a running/suspended
// VM never leaves earlier VMs partially rewritten.
func prepareFyRunCopies(ctx context.Context, source string, target *config.Config, img relocationImageTool, move func(string) string) error {
	targets, err := collectFyRunCopies(target, move)
	if err != nil {
		return err
	}
	store := registry.Store{Dir: registry.Dir(target.DataRoot)}
	for _, vm := range targets {
		disk, _ := vm.cfg["disk"].(string)
		if disk != "" && !host.IsWindowsRawDevicePath(disk) {
			if !filepath.IsAbs(disk) {
				disk = filepath.Join(source, vm.rel, disk)
			}
			if err := rebaseFyRunChain(ctx, img, target.DataRoot, disk, move(disk), move); err != nil {
				return fmt.Errorf("%s: %w", vm.name, err)
			}
		}
		if moveFyRunSettings(vm.cfg, move) {
			if err := store.UpdateVMConfig(ctx, vm.dir, func(c registry.VMConfig) error {
				moveFyRunSettings(c, move)
				return nil
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func moveFyRunSettings(cfg registry.VMConfig, move func(string) string) bool {
	changed := false
	update := func(table map[string]any, key string) {
		if path, ok := table[key].(string); ok && filepath.IsAbs(path) {
			if next := move(path); next != path {
				table[key] = next
				changed = true
			}
		}
	}
	update(cfg, "disk")
	for _, k := range []string{"opencore", "firmware_code", "firmware_vars", "installer"} {
		update(cfg.Table("q35"), k)
	}
	update(cfg.Table("gpu"), "driver_file")
	for key := range cfg.Table("extra_env") {
		update(cfg.Table("extra_env"), key)
	}
	if args, ok := cfg["extra_args"].([]any); ok {
		for i, v := range args {
			if arg, ok := v.(string); ok {
				token := []string{arg}
				if reims.RelocateArgs(token, move) {
					args[i] = token[0]
					changed = true
				}
			}
		}
	}
	return changed
}

func rebaseFyRunChain(ctx context.Context, img relocationImageTool, root, old, dst string, move func(string) string) error {
	same := func(a, b string) bool { return strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) }
	visited := map[string]bool{}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		key := strings.ToLower(filepath.Clean(old))
		if visited[key] {
			return fmt.Errorf("cyclic backing chain at %s", old)
		}
		visited[key] = true
		parent, linked, err := host.ReadQCOW2BackingPath(old)
		if !linked && (errors.Is(err, os.ErrNotExist) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)) {
			return nil
		}
		if err != nil || !linked {
			return err
		}
		next := move(parent)
		current, ok, err := host.ReadQCOW2BackingPath(dst)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("copied disk lost its backing link: %s", dst)
		}
		if !same(current, next) {
			if _, copied := config.RelativeDataPath(root, dst); !copied || same(old, dst) || !same(move(old), dst) {
				return fmt.Errorf("refusing to rebase external disk %s", dst)
			}
			src, err := os.Stat(old)
			if err != nil {
				return err
			}
			copyInfo, err := os.Lstat(dst)
			if err != nil {
				return err
			}
			if !copyInfo.Mode().IsRegular() || os.SameFile(src, copyInfo) {
				return fmt.Errorf("expected independent disk copy at %s", dst)
			}
			info, err := img.Info(ctx, next)
			if err != nil {
				return fmt.Errorf("inspect backing file %s: %w", next, err)
			}
			if info.Format != "qcow2" && info.Format != "raw" {
				return fmt.Errorf("unsupported backing format %q", info.Format)
			}
			if err := img.Rebase(ctx, fyrun.ImgRebaseOptions{Path: dst, Backing: next, BackingFormat: info.Format}); err != nil {
				return fmt.Errorf("rebase %s: %w", dst, err)
			}
			actual, linked, err := host.ReadQCOW2BackingPath(dst)
			if err != nil {
				return err
			}
			if !linked || !same(actual, next) {
				return fmt.Errorf("FyRun did not update backing path for %s", dst)
			}
		}
		old, dst = parent, next
	}
}
