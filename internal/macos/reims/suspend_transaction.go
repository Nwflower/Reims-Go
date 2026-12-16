package reims

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	rt "github.com/Nwflower/reims-go/internal/runtime"
)

var ErrVMOperationBusy = errors.New("another operation holds the VM lock")

// LockVMDirectory acquires the VM directory's mutual-exclusion lock without
// modifying its configuration. Callers that do not launch or edit this VM
// (such as inventory-wide network barriers) use it so a damaged resume journal
// in one VM cannot block operations on unrelated VMs.
func LockVMDirectory(vmDir string) (func(), error) {
	if strings.TrimSpace(vmDir) == "" {
		return nil, fmt.Errorf("VM directory is required")
	}
	f, err := os.OpenFile(filepath.Join(vmDir, ".reims-go-vm-operation.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := lockVMFile(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}

// LockVMOperation serializes GUI and CLI operations on the same VM directory
// and ensures any interrupted legacy resume configuration is restored first.
// The lock file stays in place so contenders always lock the same inode.
func LockVMOperation(vmDir string) (func(), error) {
	release, err := LockVMDirectory(vmDir)
	if err != nil {
		return nil, err
	}
	// Inspection can proceed during a recovery, but a new operation must
	// never use the previous launcher's temporary configuration.
	if err := restoreLegacyConfig(vmDir); err != nil {
		release()
		return nil, fmt.Errorf("recover VM configuration: %w", err)
	}
	return release, nil
}

type mediaFingerprint struct {
	Path   string `json:"path"`
	Volume uint64 `json:"volume"`
	FileID uint64 `json:"file_id"`
	Size   int64  `json:"size"`
	MTime  int64  `json:"mtime_ns"`
}

type suspendRecord struct {
	SuspendInfo
	ConfigHash string             `json:"config_sha256"`
	Media      []mediaFingerprint `json:"media"`
}

func fingerprintMedia(path string) (mediaFingerprint, error) {
	st, err := os.Stat(path)
	if err != nil {
		return mediaFingerprint{}, err
	}
	if !st.Mode().IsRegular() {
		return mediaFingerprint{}, fmt.Errorf("attached path is not a regular file: %s", path)
	}
	volume, id, err := mediaFileID(path, st)
	if err != nil {
		return mediaFingerprint{}, err
	}
	return mediaFingerprint{Path: path, Volume: volume, FileID: id, Size: st.Size(), MTime: st.ModTime().UnixNano()}, nil
}

func suspendConfigHash(vmDir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(vmDir, "vm.toml"))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// SealSuspend publishes a completed migration as the only usable snapshot.
// Every failure leaves the migration file available and the sender still alive.
func SealSuspend(d VMDetail, active rt.Installed, paths []string) (SuspendInfo, error) {
	if len(paths) == 0 {
		return SuspendInfo{}, fmt.Errorf("cannot seal a snapshot without attached media")
	}
	dir := d.Directory
	tmp := SuspendStatePath(dir) + ".tmp"
	state, err := openStagedSuspendState(tmp)
	if err != nil {
		return SuspendInfo{}, err
	}
	st, err := state.Stat()
	if err == nil && (!st.Mode().IsRegular() || st.Size() == 0) {
		err = fmt.Errorf("suspend snapshot is empty or is not a regular file")
	}
	if err == nil {
		err = state.Sync()
	}
	if err := errors.Join(err, state.Close()); err != nil {
		return SuspendInfo{}, err
	}
	configHash, err := suspendConfigHash(dir)
	if err != nil {
		return SuspendInfo{}, err
	}
	record := suspendRecord{
		SuspendInfo: BuildSuspendInfo(d, active, st.Size()),
		ConfigHash:  configHash,
		Media:       make([]mediaFingerprint, 0, len(paths)),
	}
	for _, path := range paths {
		item, err := fingerprintMedia(path)
		if err != nil {
			return SuspendInfo{}, fmt.Errorf("fingerprint attached media: %w", err)
		}
		record.Media = append(record.Media, item)
	}
	metaTmp := SuspendMetaPath(dir) + ".tmp"
	if err := stageSuspendRecord(metaTmp, record); err != nil {
		return SuspendInfo{}, err
	}
	if err := renameSuspendFile(tmp, SuspendStatePath(dir)); err != nil {
		return SuspendInfo{}, err
	}
	if err := renameSuspendFile(metaTmp, SuspendMetaPath(dir)); err != nil {
		return SuspendInfo{}, err
	}
	return record.SuspendInfo, nil
}

func stageSuspendRecord(path string, record suspendRecord) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	err = enc.Encode(record)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// SuspendFiles retains the sealed identities until the running QEMU has opened its media.
type SuspendFiles struct {
	State      string
	Paths      []string
	ConfigHash string
	media      []mediaFingerprint
}

// ValidateSuspendFiles checks contents and identities before starting incoming
// QEMU and returns the expected media paths for validation before load.
func ValidateSuspendFiles(d VMDetail, active rt.Installed) (SuspendFiles, error) {
	state, meta := suspendFiles(d.Directory)
	if state == "" {
		return SuspendFiles{}, os.ErrNotExist
	}
	data, err := os.ReadFile(meta)
	if err != nil {
		return SuspendFiles{}, err
	}
	var record suspendRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return SuspendFiles{}, err
	}
	if record.SchemaVersion != SuspendSchemaVersion || record.ConfigHash == "" || len(record.Media) == 0 {
		return SuspendFiles{}, fmt.Errorf("snapshot has no supported VM and media fingerprint")
	}
	st, err := os.Stat(state)
	if err != nil {
		return SuspendFiles{}, err
	}
	if !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() != record.VMStateSize {
		return SuspendFiles{}, fmt.Errorf("snapshot file size changed")
	}
	diffs := ValidateSuspendCompatibility(record.SuspendInfo, d, active)
	configHash, err := suspendConfigHash(d.Directory)
	if err != nil {
		return SuspendFiles{}, err
	}
	if configHash != record.ConfigHash {
		diffs = append(diffs, "VM configuration changed")
	}
	paths := make([]string, 0, len(record.Media))
	for _, expected := range record.Media {
		current, err := fingerprintMedia(expected.Path)
		if err != nil || current != expected {
			diffs = append(diffs, fmt.Sprintf("attached media changed (%s)", expected.Path))
		}
		paths = append(paths, expected.Path)
	}
	if len(diffs) > 0 {
		return SuspendFiles{}, errors.New(strings.Join(diffs, ", "))
	}
	slices.Sort(paths)
	return SuspendFiles{state, paths, record.ConfigHash, record.Media}, nil
}
