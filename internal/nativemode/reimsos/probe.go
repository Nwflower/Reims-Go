package reimsos

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// HostProbe includes only read-only observations and separately supplied
// deployment evidence. File presence does not prove an active S4 session.
type HostProbe struct {
	UEFI               UEFIPreflightInput           `json:"uefi"`
	Policies           map[string]VolumePolicyInput `json:"volume_policies"`
	BootCurrent        *uint16                      `json:"boot_current,omitempty"`
	FastStartupEnabled EvidenceState                `json:"fast_startup_enabled"`
	HiberfilPresent    EvidenceState                `json:"hiberfil_present"`
}

func evidence(v bool) EvidenceState {
	if v {
		return EvidenceTrue
	}
	return EvidenceFalse
}

// ErrVarNotFound is reserved for a positively identified missing variable.
var ErrVarNotFound = errors.New("EFI variable does not exist")

type firmwareReader func(string) ([]byte, error)

func (read firmwareReader) id(name string) (uint16, error) {
	raw, err := read(name)
	if err != nil {
		return 0, err
	}
	if len(raw) != 2 {
		return 0, fmt.Errorf("%w: invalid %s", ErrEvidenceUnknown, name)
	}
	return binary.LittleEndian.Uint16(raw), nil
}

func bootName(id uint16) string { return fmt.Sprintf("Boot%04X", id) }

func (read firmwareReader) bootOrder() ([]uint16, error) {
	raw, err := read("BootOrder")
	if err != nil {
		return nil, fmt.Errorf("BootOrder: %w", err)
	}
	if len(raw) == 0 || len(raw)%2 != 0 || len(raw) > 8192 {
		return nil, fmt.Errorf("%w: invalid BootOrder", ErrEvidenceUnknown)
	}
	ids := make([]uint16, len(raw)/2)
	for i := range ids {
		ids[i] = binary.LittleEndian.Uint16(raw[i*2:])
	}
	return ids, nil
}

// Keep only deployment facts that these host APIs cannot measure. Never
// carry a snapshot's safe defaults through a failed host read.
func (p *HostProbe) readFirmware(read firmwareReader, manifest UEFIPreflightInput, esp GPTPartition) error {
	p.BootCurrent = nil
	p.UEFI = UEFIPreflightInput{UEFIEnabled: p.UEFI.UEFIEnabled}
	u := &p.UEFI
	u.ThirdPartyUEFICATrusted = read.thirdPartyTrust()
	u.SignatureChainVerified = manifest.SignatureChainVerified
	u.ShimVersion, u.MokManagerVersion = manifest.ShimVersion, manifest.MokManagerVersion
	u.ShimPath, u.MokManagerPath, u.Stage2Path = manifest.ShimPath, manifest.MokManagerPath, manifest.Stage2Path
	u.ShimDefaultLoaderName, u.DeployedStage2Name = manifest.ShimDefaultLoaderName, manifest.DeployedStage2Name
	u.BitLockerRecoveryKeyAck = manifest.BitLockerRecoveryKeyAck
	u.ExpectedLoadOptionSHA256 = manifest.ExpectedLoadOptionSHA256

	if sb, err := read("SecureBoot"); err == nil && len(sb) == 1 && sb[0] <= 1 {
		u.SecureBootEnabled = evidence(sb[0] == 1)
	}
	next, err := read.id("BootNext")
	switch {
	case errors.Is(err, ErrVarNotFound):
		u.HasExistingBootNext = EvidenceFalse
	case err == nil:
		u.HasExistingBootNext = EvidenceTrue
		u.ExistingBootNextID = next
		// A numeric match never proves that this session owns BootNext.
	}
	current, err := read.id("BootCurrent")
	if err != nil {
		return fmt.Errorf("BootCurrent: %w", err)
	}
	p.BootCurrent = &current
	ids, err := read.bootOrder()
	if err != nil {
		return err
	}
	first := ids[0]
	ids = append(ids, current)
	if u.HasExistingBootNext == EvidenceTrue {
		ids = append(ids, next)
	}
	if manifest.HasReimsOSBootEntry {
		ids = append(ids, manifest.ReimsOSBootEntryID)
	}
	seen := map[uint16]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		raw, err := read(bootName(id))
		if errors.Is(err, ErrVarNotFound) && id != first && id != current {
			continue
		}
		if err != nil {
			return fmt.Errorf("%s: %w", bootName(id), err)
		}
		option, err := ParseEFILoadOption(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", bootName(id), err)
		}
		if id == first {
			u.WindowsDefaultBootOrder = option.windowsDefault(esp)
		}
		if option.boots(reimsLoader) {
			if u.HasReimsOSBootEntry {
				return fmt.Errorf("%w: ambiguous ReimsOS boot entries", ErrBootIdentityMismatch)
			}
			u.HasReimsOSBootEntry = true
			u.ReimsOSBootEntryID = id
			digest := sha256.Sum256(raw)
			matches := manifest.HasReimsOSBootEntry && manifest.ReimsOSBootEntryID == id &&
				strings.EqualFold(hex.EncodeToString(digest[:]), manifest.ExpectedLoadOptionSHA256)
			u.ReimsOSBootEntryDevicePathMatches = matches
			u.ReimsOSShimFingerprintMatches = matches && manifest.ReimsOSShimFingerprintMatches
		}
	}
	// Host mode requires a complete observation even when Secure Boot is
	// currently off. Leave the independent snapshot-only policy unchanged.
	if u.ThirdPartyUEFICATrusted == EvidenceUnknown {
		return fmt.Errorf("%w: unable to verify firmware db/dbx", ErrEvidenceUnknown)
	}
	return nil
}
