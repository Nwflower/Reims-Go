package goldengate

const (
	DefaultBuild        = "26B131"
	DefaultDonorBuild   = "25G342"
	DefaultMacOSVersion = "27.2.1"
	MinTargetDiskGiB    = 80
	MinBuildFreeGiB     = 120
)

const haoPatcherCommit = "dde50c388e6e87c9dc7d1c97c12ddd36e74bc3fc"

type UpstreamAsset struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	License string `json:"license"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256,omitempty"`
	Purpose string `json:"purpose"`
}

type Manifest struct {
	Build        string          `json:"build"`
	DonorBuild   string          `json:"donorBuild"`
	MacOSVersion string          `json:"macOSVersion"`
	Assets       []UpstreamAsset `json:"assets"`
	SystemAssets []UpstreamAsset `json:"systemAssets"`
}

func DefaultManifest() Manifest {
	return Manifest{
		Build: DefaultBuild, DonorBuild: DefaultDonorBuild, MacOSVersion: DefaultMacOSVersion,
		Assets: []UpstreamAsset{
			{ID: "hao-patcher", Name: "lythka/hao-patcher", Version: haoPatcherCommit, License: "MIT (contains BSD-4-Clause OCLP integration & wxWindows 3.1 frida-gum)",
				URL:    "https://github.com/lythka/hao-patcher/archive/" + haoPatcherCommit + ".tar.gz",
				SHA256: "c2115965f3933a8ec0b4775d4beaac52564188ae98b1251dac571776b6e88e64", Purpose: "Generic Golden Gate assembly"},
			{ID: "hao-runtime", Name: "lythka/hao-runtime", Version: "v0.0.1-beta.1 (497f12609b76)", License: "MIT",
				URL:    "https://github.com/lythka/hao-runtime/releases/download/v0.0.1-beta.1/hao-runtime-26B131-497f12609b76-public.tar.gz",
				SHA256: "d5b3f8dddb30cb289810624240411ae6d6a28448ed3597404fb92edfaacfbdc2", Purpose: "Intel userspace compatibility"},
			{ID: "opencore", Name: "OpenCorePkg", Version: "1.0.5", License: "BSD-3-Clause",
				URL:    "https://github.com/acidanthera/OpenCorePkg/releases/download/1.0.5/OpenCore-1.0.5-RELEASE.zip",
				SHA256: "2608743afe81001114a85b6fba6555edbc43813b82538e1f70220aeb0662d8be", Purpose: "x86-64 EFI bootloader"},
			{ID: "lilu", Name: "Lilu", Version: "1.7.2", License: "BSD-3-Clause",
				URL:    "https://github.com/acidanthera/Lilu/releases/download/1.7.2/Lilu-1.7.2-RELEASE.zip",
				SHA256: "53967d7dcfaab01023a33df2e969a89522f13d6654a6a56ac4711b62dabf3ab8", Purpose: "OpenCore kernel extension dependency"},
			{ID: "cryptexfixup", Name: "CryptexFixup", Version: "1.0.5", License: "BSD-3-Clause",
				URL:    "https://github.com/acidanthera/CryptexFixup/releases/download/1.0.5/CryptexFixup-1.0.5-RELEASE.zip",
				SHA256: "25041d94a0fe9a0261caf0ba89b36dfcb21682bf3c697a34bcaddc839576ab30", Purpose: "Legacy Intel cryptex support"},
			{ID: "virtualsmc", Name: "VirtualSMC", Version: "1.3.8", License: "BSD-3-Clause",
				URL:    "https://github.com/acidanthera/VirtualSMC/releases/download/1.3.8/VirtualSMC-1.3.8-RELEASE.zip",
				SHA256: "2e29a8aaf91b4eb0bcdf5913ed17e70f5cf76531122acd4132eff7813a54de8b", Purpose: "Virtual SMC"},
			{ID: "ipsw", Name: "blacktop/ipsw", Version: "3.1.737", License: "MIT",
				URL:    "https://github.com/blacktop/ipsw/releases/download/v3.1.737/ipsw_3.1.737_macOS_universal.tar.gz",
				SHA256: "a871dfbd55fef19dd433bb46964460c97fa9eeb4ee7ec8c5c29934209dc79c6e", Purpose: "Restore image extraction"},
		},
		SystemAssets: []UpstreamAsset{
			{ID: "restore-ipsw", Name: "UniversalMac_27.2.1_26B131_Restore.ipsw", Version: DefaultBuild, License: "Apple",
				URL:    "https://updates.cdn-apple.com/2026FallFCS/c202a724-db7e-4d56-917b-110aa0226507/UniversalMac_27.2.1_26B131_Restore.ipsw",
				SHA256: "233e85a09887579d47d0b195e7db72be7f204261059c6946f719acf6b300814f", Purpose: "Golden Gate restore image"},
			{ID: "kdk", Name: "Kernel_Debug_Kit_26.7.3_build_25G342.dmg", Version: DefaultDonorBuild, License: "Apple",
				URL:    "https://developer.apple.com/download/all/?q=25G342",
				SHA256: "219f27c7e039b6ab3426496e0d5852d55a31d00b3d3984d855cba04377c5dba0", Purpose: "Tahoe donor kernel extensions"},
			{ID: "tahoe-installer", Name: "InstallAssistant.pkg", Version: DefaultDonorBuild, License: "Apple",
				URL:    "https://swcdn.apple.com/content/downloads/02/21/142-54128-A_OWMUBNYT6S/xlorkwl2msc8dgn34ayr8dk2jm8xka68z3/InstallAssistant.pkg",
				SHA256: "3d9551b7a18c1fa2f86e7002a132ec3db34d7915fa842cb1e890480b51be4ef3", Purpose: "Tahoe donor files and installation metadata"},
			{ID: "hfsplus", Name: "OcBinaryData HfsPlus.efi", Version: "c2a98980d30e39a571a2843ab26aa8d2b9188094", License: "Apple",
				URL:    "https://raw.githubusercontent.com/acidanthera/OcBinaryData/c2a98980d30e39a571a2843ab26aa8d2b9188094/Drivers/HfsPlus.efi",
				SHA256: "a55b5fff36578864ba6792c4c6369c71f6f35b61dd5a853ddf8583cd36c31d8f", Purpose: "Apple HFS+ EFI driver used by the upstream assembly"},
		},
	}
}
