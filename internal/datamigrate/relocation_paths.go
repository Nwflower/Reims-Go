package datamigrate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/atomicfile"
	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/macos/stambhadriver"
	"github.com/Nwflower/reims-go/internal/plugin"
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
	if err := reims.PrepareRelocatedVMs(ctx, source, target, move); err != nil {
		return err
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
		return reims.RelocateBackingChain(ctx, target, filepath.Join(source, rel), path, move)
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
