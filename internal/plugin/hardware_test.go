package plugin

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestHardwareContract(t *testing.T) {
	const profile = `{"schema":1,"id":"Host_1","vcpu_affinity":"performance-preferred","io_affinity":"numa-local","host_simd_cap":"avx2","jit_code_cache_mib":256,"tlb_entries_per_vcpu":4096,"audio_period_frames":256,"gpu_quirks":["vk.transfer"]}`
	var p TuningProfile
	if err := json.Unmarshal([]byte(profile), &p); err != nil {
		t.Fatal(err)
	}
	if got, err := json.Marshal(p); err != nil || string(got) != profile {
		t.Fatalf("round trip: %s %v", got, err)
	}
	for _, bad := range []string{`"pauth_policy":"off"`, `"args":[]`, `"CPU":"host"`, `"schema":1`, `"ID":"x"`, `"host_simd_cap":"avx"`, `"vcpu_affinity":null`, `"tlb_entries_per_vcpu":3000`, `"audio_period_frames":63`, `"jit_code_cache_mib":2049`, `"gpu_quirks":["bad key"]`, `"gpu_quirks":null`} {
		data := []byte(`{"contributes":{"hardwareProfiles":[{"schema":1,"id":"a",` + bad + `}]}}`)
		if _, _, err := decodeManifest(data); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if json.Unmarshal([]byte(`{"schema":1,"id":"ok","gpu_quirks":[]`+strings.Repeat(" ", 65536)+"}"), &p) == nil {
		t.Fatal("oversized profile")
	}
	m := launchManifest()
	m.Permissions = []string{"device:audio-output"}
	m.Contributes.DeviceBackends = []DeviceBackend{{Kind: "audio-output", ABIMajor: 1, Features: 1, Sandbox: "appcontainer"}}
	if err := ValidateManifest(m, "", false); err != nil {
		t.Fatal(err)
	}
	if ClassifyPermission("device:audio-output") != PermHigh || ClassifyPermission("device:net") != PermHigh || ClassifyPermission("device:bogus") != PermForbidden || slices.Contains(m.Permissions, "driver:vm") {
		t.Fatal("device permissions")
	}
	for _, d := range []DeviceBackend{{Kind: "net", ABIMajor: 1, Features: 1, Sandbox: "appcontainer"}, {Kind: "audio-output", ABIMajor: 2, Features: 1, Sandbox: "appcontainer"}, {Kind: "audio-output", ABIMajor: 1, Features: 2, Sandbox: "appcontainer"}, {Kind: "audio-output", ABIMajor: 1, Features: 1, Sandbox: "none"}} {
		m.Contributes.DeviceBackends[0] = d
		if ValidateManifest(m, "", false) == nil {
			t.Errorf("accepted %+v", d)
		}
	}
	for _, key := range []string{"hardwareProfiles", "deviceBackends", "inputFilters"} {
		if ContributionCatalog[key] != ContractExperimental || slices.Contains(HostFeatures(), "contrib."+key) {
			t.Errorf("advertised experimental %q", key)
		}
	}
}

func TestSandboxConsentAndBoundary(t *testing.T) {
	m := launchManifest()
	m.Permissions = nil
	m.Entry.Sidecar = "worker.exe"
	rec := PluginRecord{ApprovedEntryHash: "hash"}
	if rec.needsApproval(m, TrustCommunity, "hash") {
		t.Fatal("existing full-permission user lost consent")
	}
	full, _ := nativeBoundary(m)
	if full.EnUS != "Full User Permissions (files & network)" {
		t.Fatal(full)
	}
	m.Sandbox = SandboxAppContainer
	title, _ := nativeBoundary(m)
	if title.EnUS != "Restricted Sandbox (AppContainer)" || !slices.Contains(ManifestRisks(m, TierL3), RiskSandbox) || slices.Contains(ManifestRisks(m, TierL3), RiskNative) {
		t.Fatal("sandbox risk")
	}
	rec.ApprovedSandbox = m.Sandbox
	m.Sandbox = ""
	if !rec.needsApproval(m, TrustCommunity, "hash") {
		t.Fatal("sandbox downgrade silently approved")
	}
	m.Sandbox = "unknown"
	if ValidateManifest(m, "", false) == nil {
		t.Fatal("unsupported sandbox")
	}
}
