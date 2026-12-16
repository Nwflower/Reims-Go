package goldengate

import _ "embed"

//go:embed assets/reims_amd_unified_layer.rs
var amdLayerSource []byte

//go:embed assets/VkLayer_reims_amd_unified.json
var amdLayerManifest []byte

//go:embed assets/guest_assemble_driver.py
var guestAssembleDriverPy []byte

//go:embed assets/rgfx_pointer_fix.py
var rgfxPointerFixPy []byte

//go:embed assets/guest-tools-agent.py
var guestToolsAgentPy []byte

//go:embed assets/bootstrap.sh.tmpl
var recoveryBootstrapTemplate string

//go:embed assets/apply-golden-gate-tweaks.command
var goldenGateTweaksScript string
