//go:build windows

package reimsos

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/executil"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	kernel32ReimsOS = windows.NewLazySystemDLL("kernel32.dll")
	firmwareType    = kernel32ReimsOS.NewProc("GetFirmwareType")
	getFirmwareVar  = kernel32ReimsOS.NewProc("GetFirmwareEnvironmentVariableW")
)

func firmwareNamespace(name string) string {
	if name == "db" || name == "dbx" {
		return "{d719b2cb-3d3a-4596-a3bc-dad00e67656f}"
	}
	return "{8BE4DF61-93CA-11D2-AA0D-00E098032B8C}"
}

func readFirmwareVariable(name string) ([]byte, error) {
	if err := getFirmwareVar.Find(); err != nil {
		return nil, err
	}
	key, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	guid := windows.StringToUTF16Ptr(firmwareNamespace(name))
	buf := make([]byte, 128<<10)
	n, _, e := getFirmwareVar.Call(uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(guid)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		if errors.Is(e, windows.ERROR_ENVVAR_NOT_FOUND) {
			return nil, ErrVarNotFound
		}
		return nil, e
	}
	return buf[:n], nil
}

func probeFirmwareType() EvidenceState {
	var kind uint32
	if firmwareType.Find() == nil {
		ok, _, _ := firmwareType.Call(uintptr(unsafe.Pointer(&kind)))
		if ok != 0 && (kind == 1 || kind == 2) {
			return evidence(kind == 2)
		}
	}
	return EvidenceUnknown
}

func probeFilesystem(id string) VolumeFilesystem {
	root, err := windows.UTF16PtrFromString(`\\?\Volume{` + id + `}\`)
	var name [64]uint16
	if err != nil || windows.GetVolumeInformation(root, nil, 0, nil, nil, nil, &name[0], uint32(len(name))) != nil {
		return ""
	}
	return VolumeFilesystem(strings.ToLower(windows.UTF16ToString(name[:])))
}

func (p *HostProbe) readPower(systemID string) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\Session Manager\Power`, registry.QUERY_VALUE)
	if err == nil {
		defer k.Close()
		if value, kind, err := k.GetIntegerValue("HiberbootEnabled"); err == nil && kind == registry.DWORD && value <= 1 {
			p.FastStartupEnabled = evidence(value == 1)
		}
	}
	path := `\\?\Volume{` + systemID + `}\hiberfil.sys`
	info, err := os.Lstat(path)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		p.HiberfilPresent = EvidenceFalse
	}
	if err == nil && info.Mode().IsRegular() {
		p.HiberfilPresent = EvidenceTrue
	}
}

//go:embed probe_bitlocker.ps1
var bitLockerQuery string

//go:embed probe_esp.ps1
var espQuery string

func systemESP() (GPTPartition, error) {
	var esp GPTPartition
	if err := queryHost(espQuery, &esp); err != nil {
		return GPTPartition{}, err
	}
	if !esp.valid() {
		return GPTPartition{}, ErrEvidenceUnknown
	}
	return esp, nil
}

type encryptionStatus struct {
	ID         string
	Protection *uint32
	Conversion *uint32
	Types      []int
}

func queryHost(script string, result any) error {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ps := filepath.Join(dir, "WindowsPowerShell", "v1.0", "powershell.exe")
	cmd := executil.CommandHidden(ctx, ps, "-NoProfile", "-NonInteractive", "-NoLogo", "-Command", "-")
	cmd.Stdin = strings.NewReader(script + "\n\n")
	data, err := cmd.Output()
	if err != nil {
		return err
	}
	return json.Unmarshal(data, result)
}

func (p *HostProbe) readEncryption(systemID string, rows []encryptionStatus) error {
	active := false
	encrypted := map[string]EvidenceState{}
	for _, row := range rows {
		id := normalizeVolume(row.ID)
		if id == "" || encrypted[id] != EvidenceUnknown || row.Protection == nil || *row.Protection > 1 ||
			row.Conversion == nil || *row.Conversion > 1 || (*row.Conversion == 0 && *row.Protection != 0) {
			return fmt.Errorf("%w: ambiguous BitLocker status", ErrEvidenceUnknown)
		}
		encrypted[id] = evidence(*row.Conversion == 1)
		active = active || *row.Conversion == 1
		if policy, ok := p.Policies[id]; ok {
			policy.DataVolumeBitLocker = encrypted[id]
			for _, code := range row.Types {
				switch code {
				case 3:
					policy.BitLockerProtectors = append(policy.BitLockerProtectors, ProtectorRecoveryPassword)
				case 8:
					policy.BitLockerProtectors = append(policy.BitLockerProtectors, ProtectorPassword)
				}
			}
			p.Policies[id] = policy
		}
	}
	if encrypted[systemID] == EvidenceUnknown {
		return fmt.Errorf("%w: system BitLocker status", ErrEvidenceUnknown)
	}
	for id, policy := range p.Policies {
		if encrypted[id] == EvidenceUnknown {
			return fmt.Errorf("%w: missing BitLocker volume %s", ErrEvidenceUnknown, id)
		}
		policy.SystemDriveEncrypted = encrypted[systemID]
		p.Policies[id] = policy
	}
	p.UEFI.AnyBitLockerActive = evidence(active)
	return nil
}

// ProbeHost performs no privilege adjustment. Access denied, missing APIs and
// incomplete WMI results must never be interpreted as negative observations.
func ProbeHost(system string, chain []DiskChainEntry, manifest UEFIPreflightInput) (HostProbe, error) {
	p := HostProbe{Policies: make(map[string]VolumePolicyInput)}
	systemID := normalizeVolume(system)
	p.UEFI.UEFIEnabled = probeFirmwareType()
	var problems []error
	if p.UEFI.UEFIEnabled == EvidenceTrue {
		esp, err := systemESP()
		if err != nil {
			problems = append(problems, fmt.Errorf("%w: system ESP: %w", ErrEvidenceUnknown, err))
		}
		if err := p.readFirmware(readFirmwareVariable, manifest, esp); err != nil {
			problems = append(problems, err)
		}
	}
	p.readPower(systemID)
	if p.FastStartupEnabled == EvidenceUnknown || p.HiberfilPresent == EvidenceUnknown {
		problems = append(problems, fmt.Errorf("%w: fast startup or hiberfil.sys", ErrEvidenceUnknown))
	}
	for _, entry := range chain {
		id := normalizeVolume(entry.VolumeGUID)
		if _, seen := p.Policies[id]; !seen {
			p.Policies[id] = VolumePolicyInput{Filesystem: probeFilesystem(id)}
		}
	}
	var rows []encryptionStatus
	err := queryHost(bitLockerQuery, &rows)
	if err == nil {
		err = p.readEncryption(systemID, rows)
	}
	if err != nil {
		problems = append(problems, fmt.Errorf("%w: BitLocker: %w", ErrEvidenceUnknown, err))
	}
	return p, errors.Join(problems...)
}
