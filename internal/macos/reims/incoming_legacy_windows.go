package reims

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Nwflower/reims-go/pkg/atomicfile"
	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
)

// The original stays intact in a same-directory backup until ctl has finished reading.
// Only the exact temporary bytes can be rolled back after an interrupted start.
type resumeJournal struct {
	Original  string
	Temporary string
}

const resumeMarker = ".reims-go-resume.json"
const resumeBackup = ".reims-go-resume.original"

// Give older ctl builds the original settings before they inspect a VM.
// A busy or damaged journal belongs to one VM, never the whole inventory.
func (c *Client) recoverForInspection(name string) {
	if c.registryDir == "" {
		return
	}
	vms, err := readRegisteredVMs(c.registryDir)
	if err != nil {
		slog.Warn("Cannot inspect VM registry for interrupted restores", "error", err)
		return
	}
	for _, vm := range vms {
		if name != "" && vm.Name != name {
			continue
		}
		if _, err := os.Lstat(filepath.Join(vm.Directory, resumeMarker)); err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				slog.Warn("Cannot inspect resume journal", "vm", vm.Name, "error", err)
			}
			continue
		}
		release, err := LockVMOperation(vm.Directory)
		if err != nil {
			if !errors.Is(err, ErrVMOperationBusy) {
				slog.Warn("Cannot recover VM configuration", "vm", vm.Name, "error", err)
			}
			continue
		}
		release()
	}
}

func stageLegacyConfig(dir, launchArgs, original string) (string, error) {
	path := filepath.Join(dir, "vm.toml")
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != original {
		return "", fmt.Errorf("VM configuration changed before temporary launch")
	}
	args, err := ShellArgs(launchArgs)
	if err != nil {
		return "", err
	}
	for _, arg := range args {
		key, _, _ := strings.Cut(arg, "=")
		if key == "-incoming" || key == "--incoming" || key == "-pidfile" || key == "--pidfile" {
			return "", fmt.Errorf("cannot override %s on a legacy resume", arg)
		}
	}
	// A dangling option at the end of extra_args must never consume -incoming.
	line, err := toml.Marshal(map[string][]string{"extra_args": append([]string{"-incoming", "defer"}, args...)})
	if err != nil {
		return "", err
	}
	// Locate only the root assignment, including a multiline array. Nested
	// settings, quoting and all other bytes remain those of the sealed file.
	var parser unstable.Parser
	parser.Reset(raw)
	var start, end uint32
	for parser.NextExpression() {
		n := parser.Expression()
		if n.Kind != unstable.KeyValue {
			break
		}
		keys := n.Key()
		if keys.Next() && string(keys.Node().Data) == "extra_args" && !keys.Next() {
			start, end = n.Raw.Offset, n.Raw.Offset+n.Raw.Length
			break
		}
	}
	if err := parser.Error(); err != nil {
		return "", err
	}
	candidate := slices.Concat(raw[:start], line, raw[end:])
	j := resumeJournal{Original: original, Temporary: fmt.Sprintf("%x", sha256.Sum256(candidate))}
	marker := filepath.Join(dir, resumeMarker)
	tmp, err := os.CreateTemp(dir, ".reims-go-incoming-*.toml")
	if err != nil {
		return "", err
	}
	staged := tmp.Name()
	defer os.Remove(staged)
	_, err = tmp.Write(candidate)
	if err := errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return "", err
	}
	if err := atomicfile.WriteJSON(marker, j, 0600); err != nil {
		return "", err
	}
	backup := filepath.Join(dir, resumeBackup)
	if err := moveConfig(path, backup); err != nil {
		return "", errors.Join(err, RemoveSuspendFile(marker))
	}
	// A writer outside the VM lock can win the rename after the initial read.
	moved, err := os.ReadFile(backup)
	if err != nil || !slices.Equal(moved, raw) {
		change := errors.Join(err, fmt.Errorf("configuration changed while staging legacy resume"))
		if restoreErr := moveConfig(backup, path); restoreErr != nil {
			return "", errors.Join(change, restoreErr)
		}
		return "", errors.Join(change, RemoveSuspendFile(marker))
	}
	if err := moveConfig(staged, path); err != nil {
		return "", errors.Join(err, restoreLegacyConfig(dir))
	}
	return j.Temporary, nil
}

func restoreLegacyConfig(dir string) error {
	marker := filepath.Join(dir, resumeMarker)
	data, err := os.ReadFile(marker)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var journal resumeJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		return fmt.Errorf("corrupt resume journal %s: %w", marker, err)
	}
	path := filepath.Join(dir, "vm.toml")
	backup := filepath.Join(dir, resumeBackup)
	raw, err := os.ReadFile(backup)
	if errors.Is(err, os.ErrNotExist) {
		sum, sumErr := suspendConfigHash(dir)
		// Interrupted before staging, or after putting the original back.
		if sumErr == nil && sum == journal.Original {
			return RemoveSuspendFile(marker)
		}
		if sumErr == nil && sum == journal.Temporary {
			return fmt.Errorf("missing resume backup %s while vm.toml still has temporary resume settings (journal %s)", backup, marker)
		}
		return fmt.Errorf("missing resume backup %s and vm.toml differs from recorded original (journal %s)", backup, marker)
	}
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != journal.Original {
		return fmt.Errorf("original VM configuration changed, retained %s (journal %s)", backup, marker)
	}
	if err := removeTemporaryConfig(path, journal.Temporary); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("cannot restore vm.toml, retained %s: %w", backup, err)
	}
	if err := moveConfig(backup, path); err != nil {
		return fmt.Errorf("cannot restore vm.toml, retained %s: %w", backup, err)
	}
	sum, err := suspendConfigHash(dir)
	if err != nil {
		return err
	}
	if sum != journal.Original {
		return fmt.Errorf("VM configuration changed during restore")
	}
	return RemoveSuspendFile(marker)
}
