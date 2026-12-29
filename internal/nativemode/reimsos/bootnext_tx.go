package reimsos

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

// UEFIVarStore returns ErrVarNotFound only for confirmed absence. Boot*
// variables use the EFI global namespace. ReimsOSLastConsumedNonce belongs
// to 9fcce415-0ef6-4c50-8ef8-da90fc07a6c0. Values exclude EFI attributes.
// There is deliberately no host implementation of the mutating interface.
type UEFIVarStore interface {
	ReadVar(name string) ([]byte, error)
	WriteVar(name string, value []byte) error
	DeleteVar(name string) error
}

type RebootTrigger interface{ Reboot() error }

type BootNextTransaction struct {
	Store         UEFIVarStore
	Trigger       RebootTrigger
	DataRoot      string // reims-go directory on the verified target volume
	ResolveVolume VolumeResolver
	ResolveESP    func() (GPTPartition, error) // defaults to a fresh host query under lock
}

type BootNextRequest struct {
	Preflight             UEFIPreflightInput
	ExplicitUserConfirmed bool
	TargetVolumeGUID      string
	TargetBootID          uint16
	LoadOption            []byte // exact bytes pinned by the verified deployment manifest
}

type BootNextWriteReceipt struct {
	WrittenBootID           uint16
	PreviousBootNextExisted bool
	ReimsOSLoadOptionHash   [sha256.Size]byte
	WrittenAt               time.Time
	proof                   *writeProof
}

// Process-local capability. A copied receipt is valid only for this transaction
// and generation. Reconstructing its public fields or decoding JSON cannot mint it.
type writeProof struct {
	issuer  *BootNextTransaction
	store   UEFIVarStore
	retired atomic.Bool
	issued  BootNextWriteReceipt
	handoff []byte
	root    string
}

var (
	errOwnership = errors.New("BootNext ownership unverified, preserving firmware and handoff")
	volumeUUID   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func VerifyRollbackOwnership(receipt BootNextWriteReceipt, currentHasBootNext bool, currentBootNextID uint16, currentOptionHash [sha256.Size]byte) bool {
	return receipt.proof != nil && !receipt.proof.retired.Load() && receipt == receipt.proof.issued && !receipt.PreviousBootNextExisted &&
		CanSafelyRollbackBootNext(currentHasBootNext, currentBootNextID, true, receipt.WrittenBootID) &&
		currentOptionHash == receipt.ReimsOSLoadOptionHash
}

func (tx *BootNextTransaction) requireVacant(name string) error {
	_, err := tx.Store.ReadVar(name)
	if errors.Is(err, ErrVarNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check %s: %w", name, err)
	}
	if name == "BootNext" {
		return ErrThirdPartyBootNextConflict
	}
	return fmt.Errorf("%w: %s already occupied", ErrBootIdentityMismatch, name)
}

func (tx *BootNextTransaction) checkDefault(esp GPTPartition) ([]uint16, error) {
	order, err := firmwareReader(tx.Store.ReadVar).bootOrder()
	if err != nil {
		return nil, errors.Join(ErrDefaultBootNotWindows, err)
	}
	raw, err := tx.Store.ReadVar(bootName(order[0]))
	if err != nil {
		return nil, errors.Join(ErrDefaultBootNotWindows, err)
	}
	opt, err := ParseEFILoadOption(raw)
	if err != nil || opt.windowsDefault(esp) != EvidenceTrue {
		return nil, errors.Join(ErrDefaultBootNotWindows, err)
	}
	return order, nil
}

func (tx *BootNextTransaction) prepareEntry(req BootNextRequest, rebuild bool, esp GPTPartition) error {
	name := bootName(req.TargetBootID)
	if rebuild {
		order, err := tx.checkDefault(esp)
		if err != nil {
			return err
		}
		if slices.Contains(order, req.TargetBootID) {
			return fmt.Errorf("%w: %s reserved in BootOrder", ErrBootIdentityMismatch, name)
		}
		if err := tx.requireVacant(name); err != nil {
			return err
		}
		if err := tx.Store.WriteVar(name, bytes.Clone(req.LoadOption)); err != nil {
			return fmt.Errorf("create %s: %w", name, err)
		}
	} else if req.TargetBootID != req.Preflight.ReimsOSBootEntryID {
		return ErrBootIdentityMismatch
	}
	raw, err := tx.Store.ReadVar(name)
	if err != nil {
		return err
	}
	if !bytes.Equal(raw, req.LoadOption) {
		return fmt.Errorf("%w: %s readback mismatch", ErrBootIdentityMismatch, name)
	}
	return nil
}

// Reserve the high-water mark even on rollback. Phase C can move handoff.json
// away and a failed attempt must never issue the same nonce a second time.
func (tx *BootNextTransaction) reserveHandoff(volume string) ([]byte, error) {
	path := filepath.Join(tx.DataRoot, "handoff.json")
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("unresolved prior handoff.json")
	}
	raw, err := tx.Store.ReadVar("ReimsOSLastConsumedNonce")
	if err != nil || len(raw) != 8 {
		return nil, fmt.Errorf("%w: missing or malformed consumed nonce", ErrEvidenceUnknown)
	}
	last := binary.LittleEndian.Uint64(raw)
	counter := filepath.Join(tx.DataRoot, "handoff.nonce")
	saved, err := os.ReadFile(counter)
	if err == nil {
		if len(saved) != 8 {
			return nil, fmt.Errorf("%w: malformed issued nonce", ErrEvidenceUnknown)
		}
		last = max(last, binary.LittleEndian.Uint64(saved))
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if last == math.MaxUint64 {
		return nil, ErrHandoffReplay
	}
	next := last + 1
	if err := atomicfile.Write(counter, binary.LittleEndian.AppendUint64(nil, next), 0600); err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Nonce        uint64 `json:"nonce"`
		VolumeGUID   string `json:"volume_guid"`
		RebootIntent bool   `json:"reboot_intent"`
	}{next, volume, true})
}

func (tx *BootNextTransaction) lock() (func(), error) {
	if tx.Store == nil || !filepath.IsAbs(tx.DataRoot) {
		return nil, errors.New("UEFI store and absolute data root required")
	}
	return filelock.AcquireTimeout(context.Background(), filepath.Join(tx.DataRoot, "handoff.lock"), 5*time.Second, 0)
}

func (tx *BootNextTransaction) Execute(req BootNextRequest) (BootNextWriteReceipt, error) {
	var empty BootNextWriteReceipt
	result, err := EvaluateUEFIPreflight(req.Preflight)
	if err != nil {
		return empty, err
	}
	if !req.ExplicitUserConfirmed || tx.Trigger == nil {
		return empty, errors.New("explicit confirmation and reboot trigger required")
	}
	// Never take over an earlier request, even if an old snapshot marks it ours.
	if req.Preflight.HasExistingBootNext != EvidenceFalse {
		return empty, ErrThirdPartyBootNextConflict
	}
	volume := normalizeVolume(req.TargetVolumeGUID)
	if !volumeUUID.MatchString(volume) || volume == "00000000-0000-0000-0000-000000000000" {
		return empty, ErrBootIdentityMismatch
	}
	req.LoadOption = bytes.Clone(req.LoadOption)
	digest := sha256.Sum256(req.LoadOption)
	option, err := ParseEFILoadOption(req.LoadOption)
	if err != nil || !option.boots(reimsLoader) || !strings.EqualFold(req.Preflight.ShimPath, reimsLoader) ||
		!strings.EqualFold(req.Preflight.ExpectedLoadOptionSHA256, hex.EncodeToString(digest[:])) {
		return empty, ErrBootIdentityMismatch
	}
	dir, err := os.Open(tx.DataRoot)
	if err != nil {
		return empty, err
	}
	defer dir.Close()
	actual, err := tx.ResolveVolume.volumeID(dir)
	if err != nil {
		return empty, err
	}
	if actual != volume {
		return empty, fmt.Errorf("%w: handoff directory is on another volume", ErrBootIdentityMismatch)
	}
	unlock, err := tx.lock()
	if err != nil {
		return empty, err
	}
	defer unlock()
	if err := tx.requireVacant("BootNext"); err != nil {
		return empty, err
	}
	resolve := tx.ResolveESP
	if resolve == nil {
		resolve = systemESP
	}
	esp, err := resolve()
	if err != nil || !esp.valid() {
		return empty, errors.Join(ErrDefaultBootNotWindows, err)
	}
	if _, err := tx.checkDefault(esp); err != nil {
		return empty, err
	}
	handoff, err := tx.reserveHandoff(volume)
	if err != nil {
		return empty, err
	}
	if err := tx.prepareEntry(req, result.NeedsBootEntryRebuild, esp); err != nil {
		return empty, err
	}
	if _, err := tx.checkDefault(esp); err != nil {
		return empty, err
	}
	if err := tx.requireVacant("BootNext"); err != nil {
		return empty, err
	}
	value := binary.LittleEndian.AppendUint16(nil, req.TargetBootID)
	if err := tx.Store.WriteVar("BootNext", value); err != nil {
		return empty, fmt.Errorf("write BootNext: %w", err)
	}
	current, err := firmwareReader(tx.Store.ReadVar).id("BootNext")
	if err != nil || current != req.TargetBootID {
		return empty, errors.Join(errOwnership, err)
	}
	proof := &writeProof{issuer: tx, root: tx.DataRoot, store: tx.Store}
	receipt := BootNextWriteReceipt{WrittenBootID: current, ReimsOSLoadOptionHash: digest, WrittenAt: time.Now(), proof: proof}
	proof.issued = receipt
	if err := atomicfile.Write(filepath.Join(tx.DataRoot, "handoff.json"), handoff, 0600); err != nil {
		return receipt, errors.Join(fmt.Errorf("write handoff: %w", err), tx.rollbackLocked(receipt))
	}
	proof.handoff = handoff
	if err := tx.checkOwnership(receipt); err != nil {
		return receipt, err
	}
	if err := tx.Trigger.Reboot(); err != nil {
		return receipt, errors.Join(fmt.Errorf("reboot: %w", err), tx.rollbackLocked(receipt))
	}
	return receipt, nil
}

func (tx *BootNextTransaction) checkOwnership(r BootNextWriteReceipt) error {
	if r.proof == nil || r.proof.issuer != tx || r.proof.root != tx.DataRoot || r != r.proof.issued || r.proof.retired.Load() {
		return errOwnership
	}
	// Once a change is observed, even a later same-ID replacement cannot
	// make the old receipt valid again.
	if err := r.proof.matchHandoff(); err != nil {
		r.proof.retired.Store(true)
		return err
	}
	raw, err := r.proof.store.ReadVar(bootName(r.WrittenBootID))
	if err != nil {
		r.proof.retired.Store(true)
		return errors.Join(errOwnership, err)
	}
	hash := sha256.Sum256(raw)
	current, err := firmwareReader(r.proof.store.ReadVar).id("BootNext")
	if err != nil || !VerifyRollbackOwnership(r, true, current, hash) {
		r.proof.retired.Store(true)
		return errors.Join(errOwnership, err)
	}
	return nil
}

func (proof *writeProof) matchHandoff() error {
	if proof.handoff == nil {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(proof.root, "handoff.json"))
	if err != nil || !bytes.Equal(data, proof.handoff) {
		return errors.Join(errOwnership, err)
	}
	return nil
}

func (tx *BootNextTransaction) rollbackLocked(r BootNextWriteReceipt) error {
	if err := tx.checkOwnership(r); err != nil {
		return err
	}
	if err := r.proof.store.DeleteVar("BootNext"); err != nil {
		if errors.Is(err, ErrVarNotFound) {
			// Confirmed absence breaks transaction ownership; retire receipt so a
			// later unrelated BootNext with the same ID cannot be deleted.
			r.proof.retired.Store(true)
			return errors.Join(errOwnership, err)
		}
		// A transient delete failure keeps the receipt live so retry must pass checkOwnership again.
		return err
	}
	r.proof.retired.Store(true)
	if r.proof.handoff != nil {
		if err := r.proof.matchHandoff(); err != nil {
			return err
		}
		return os.Remove(filepath.Join(tx.DataRoot, "handoff.json"))
	}
	return nil
}

// Rollback handles a later cancellation. The caller must retain the live receipt.
func (tx *BootNextTransaction) Rollback(receipt BootNextWriteReceipt) error {
	unlock, err := tx.lock()
	if err != nil {
		return err
	}
	defer unlock()
	return tx.rollbackLocked(receipt)
}
