package pluginproto

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
)

const SandboxAppContainer = "appcontainer"

// TuningProfile mirrors contracts-v1.3's zero-code TuningProfile. No raw
// options, identity registers or guest memory policy cross this boundary.
type TuningProfile struct {
	Schema            uint32   `json:"schema"`
	ID                string   `json:"id"`
	VCPUAffinity      string   `json:"vcpu_affinity,omitempty"`
	IOAffinity        string   `json:"io_affinity,omitempty"`
	HostSIMDCap       string   `json:"host_simd_cap,omitempty"`
	JITCodeCacheMiB   *uint32  `json:"jit_code_cache_mib,omitempty"`
	TLBEntriesPerVCPU *uint32  `json:"tlb_entries_per_vcpu,omitempty"`
	AudioPeriodFrames *uint32  `json:"audio_period_frames,omitempty"`
	GPUQuirks         []string `json:"gpu_quirks,omitempty"`
}

// DeviceBackend describes a prospective isolated RDBP worker. This catalog
// does not register a VM driver or negotiate queues and shared memory.
type DeviceBackend struct {
	Kind     string `json:"kind"`
	ABIMajor uint16 `json:"abiMajor"`
	Features uint64 `json:"features"`
	Sandbox  string `json:"sandbox"`
}

// decodeExact rejects duplicate, case-folded and unknown keys even during
// the manifest reader's permissive compatibility pass.
func decodeExact(data []byte, fields map[string]any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return fmt.Errorf("expected contribution object")
	}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		key, ok := token.(string)
		if !ok || fields[key] == nil {
			return fmt.Errorf("invalid or repeated contribution field %q", key)
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return err
		}
		if _, optional := fields[key].(**uint32); !optional && string(value) == "null" {
			return fmt.Errorf("null %s", key)
		}
		if err := json.Unmarshal(value, fields[key]); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		delete(fields, key)
	}
	_, err := dec.Token()
	return err
}

func (p *TuningProfile) UnmarshalJSON(data []byte) error {
	if len(data) > 64*1024 {
		return fmt.Errorf("TuningProfile exceeds 64 KiB")
	}
	*p = TuningProfile{VCPUAffinity: "auto", IOAffinity: "auto", HostSIMDCap: "auto"}
	if err := decodeExact(data, map[string]any{
		"schema": &p.Schema, "id": &p.ID, "vcpu_affinity": &p.VCPUAffinity, "io_affinity": &p.IOAffinity,
		"host_simd_cap": &p.HostSIMDCap, "jit_code_cache_mib": &p.JITCodeCacheMiB, "tlb_entries_per_vcpu": &p.TLBEntriesPerVCPU,
		"audio_period_frames": &p.AudioPeriodFrames, "gpu_quirks": &p.GPUQuirks,
	}); err != nil {
		return err
	}
	if p.VCPUAffinity == "" || p.IOAffinity == "" || p.HostSIMDCap == "" {
		return fmt.Errorf("empty TuningProfile policy")
	}
	return p.Validate()
}

var hardwareID = regexp.MustCompile("^[A-Za-z0-9_.-]+$")

func (p TuningProfile) Validate() error {
	if p.Schema != 1 || len(p.ID) > 96 || !hardwareID.MatchString(p.ID) {
		return fmt.Errorf("invalid TuningProfile schema or id %q", p.ID)
	}
	affinity := []string{"", "auto", "performance-preferred", "efficiency-preferred", "numa-local"}
	if !slices.Contains(affinity, p.VCPUAffinity) || !slices.Contains(affinity, p.IOAffinity) || !slices.Contains([]string{"", "auto", "sse2", "avx2", "avx512"}, p.HostSIMDCap) {
		return fmt.Errorf("invalid TuningProfile affinity or SIMD cap")
	}
	if n := p.JITCodeCacheMiB; n != nil && (*n < 16 || *n > 2048) {
		return fmt.Errorf("invalid jit_code_cache_mib")
	}
	if n := p.TLBEntriesPerVCPU; n != nil && (*n < 256 || *n > 65536 || *n&(*n-1) != 0) {
		return fmt.Errorf("invalid tlb_entries_per_vcpu")
	}
	if n := p.AudioPeriodFrames; n != nil && (*n < 64 || *n > 8192) {
		return fmt.Errorf("invalid audio_period_frames")
	}
	if len(p.GPUQuirks) > 64 {
		return fmt.Errorf("too many gpu_quirks")
	}
	for _, q := range p.GPUQuirks {
		if len(q) > 64 || !hardwareID.MatchString(q) {
			return fmt.Errorf("invalid gpu quirk %q", q)
		}
	}
	return nil
}

func (d *DeviceBackend) UnmarshalJSON(data []byte) error {
	*d = DeviceBackend{}
	return decodeExact(data, map[string]any{"kind": &d.Kind, "abiMajor": &d.ABIMajor, "features": &d.Features, "sandbox": &d.Sandbox})
}

func ValidDeviceKind(kind string) bool {
	switch kind {
	case "audio-output", "audio-input", "net", "usb", "wlan", "bluetooth", "block", "vsock", "scanout-read-only":
		return true
	}
	return false
}
