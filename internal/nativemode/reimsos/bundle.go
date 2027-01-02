package reimsos

import (
	"fmt"
	"strings"
)

// normalizeVolume accepts Windows volume names and the bare GUIDs used by
// initramfs. Keep device identifiers intact on other platforms.
func normalizeVolume(name string) string {
	name = strings.TrimRight(strings.ToLower(strings.TrimSpace(name)), `\/`)
	if id, ok := strings.CutPrefix(name, `\\?\volume{`); ok && strings.HasSuffix(id, "}") {
		return strings.TrimSuffix(id, "}")
	}
	return name
}

// ValidateMultiVolumePolicies requires explicit evidence for every volume,
// including backing files reached through reparse points.
func ValidateMultiVolumePolicies(chain []DiskChainEntry, policies map[string]VolumePolicyInput) error {
	if len(chain) == 0 {
		return fmt.Errorf("%w: empty disk chain", ErrEvidenceUnknown)
	}
	byID := make(map[string]VolumePolicyInput, len(policies))
	for key, policy := range policies {
		id := normalizeVolume(key)
		if _, dup := byID[id]; dup || id == "" {
			return fmt.Errorf("%w: invalid or duplicate volume %q", ErrEvidenceUnknown, key)
		}
		byID[id] = policy
	}
	seen := map[string]bool{}
	single := false
	for _, entry := range chain {
		id := normalizeVolume(entry.VolumeGUID)
		if seen[id] {
			continue
		}
		policy, ok := byID[id]
		if !ok {
			return fmt.Errorf("%w: missing policy for volume %q", ErrEvidenceUnknown, id)
		}
		seen[id] = true
		single = single || policy.EnforceSingleDataVolume
		if single && len(seen) > 1 {
			return fmt.Errorf("%w: v1 requires one data volume", ErrBootIdentityMismatch)
		}
		if err := ValidateDataVolumePolicy(policy); err != nil {
			return fmt.Errorf("volume %q: %w", id, err)
		}
	}
	return nil
}

func EvaluatePreflightBundle(chain []DiskChainEntry, policies map[string]VolumePolicyInput, uefi UEFIPreflightInput) (UEFIPreflightResult, error) {
	for id, policy := range policies {
		if policy.DataVolumeBitLocker == EvidenceTrue && uefi.AnyBitLockerActive == EvidenceFalse {
			return UEFIPreflightResult{}, fmt.Errorf("%w: volume %q contradicts any_bitlocker_active=false", ErrEvidenceUnknown, id)
		}
	}
	if err := ValidateMultiVolumePolicies(chain, policies); err != nil {
		return UEFIPreflightResult{}, err
	}
	return EvaluateUEFIPreflight(uefi)
}
