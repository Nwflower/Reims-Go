package plugin

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	reSVGScriptTag     = regexp.MustCompile(`(?i)<\s*script\b`)
	reSVGEventAttr     = regexp.MustCompile(`(?i)\bon[a-z]{2,32}\s*=`)
	reSVGJavascriptURI = regexp.MustCompile(`(?i)javascript\s*:`)
	reSVGForeignObject = regexp.MustCompile(`(?i)<\s*foreignobject\b`)

	reJSWailsGo      = regexp.MustCompile(`(?i)\b(?:window|globalThis|self|parent|top)\s*(?:\.\s*go\b|\[\s*['"]go['"]\s*\])`)
	reJSWailsRuntime = regexp.MustCompile(`(?i)\b(?:window|globalThis|self|parent|top)\s*(?:\.\s*runtime\b|\[\s*['"]runtime['"]\s*\])`)
	reJSEval         = regexp.MustCompile(`\beval\s*\(`)
	reJSNewFunction  = regexp.MustCompile(`\bnew\s+Function\s*\(`)
	reJSFunctionCall = regexp.MustCompile(`(?:^|[^.\w$])Function\s*\(`)
	reJSDocCookie    = regexp.MustCompile(`\bdocument\s*\.\s*cookie\b`)
	reJSDocWrite     = regexp.MustCompile(`\bdocument\s*\.\s*write(?:ln)?\s*\(`)
	reJSScriptTag    = regexp.MustCompile(`(?i)<\s*script\b`)
	reJSCreateScript = regexp.MustCompile(`(?i)\bcreateElement\s*\(\s*['"]script['"]\s*\)`)
	reJSNetworkCall  = regexp.MustCompile(`\b(?:fetch\s*\(|XMLHttpRequest\b|WebSocket\b|EventSource\b|navigator\s*\.\s*sendBeacon\s*\()`)
)

func finalizeScanReport(rep *ScanReport) {
	rep.HardBlocked = len(rep.HardFindings) > 0
	rep.Passed = !rep.HardBlocked
	if rep.HardBlocked {
		rep.Headline = LocalizedText{
			ZhCN: fmt.Sprintf("拦截：发现 %d 项硬性安全/合规违规，拒绝安装", len(rep.HardFindings)),
			EnUS: fmt.Sprintf("Blocked: %d hard security/policy violation(s) found; installation refused", len(rep.HardFindings)),
		}
		return
	}
	highCount := 0
	for _, c := range rep.Capabilities {
		if c.Level == PermHigh {
			highCount++
		}
	}
	if rep.Tier == TierL3 || highCount > 0 {
		rep.Headline = LocalizedText{
			ZhCN: fmt.Sprintf("通过静态准入，包含 %d 项高危能力，启用前需人工确认", maxInt(highCount, 1)),
			EnUS: fmt.Sprintf("Passed static gate with %d high-risk capability item(s); explicit user approval required", maxInt(highCount, 1)),
		}
		return
	}
	if len(rep.PendingFindings) > 0 {
		rep.Headline = LocalizedText{
			ZhCN: fmt.Sprintf("通过静态准入（%d 项提示信息）", len(rep.PendingFindings)),
			EnUS: fmt.Sprintf("Passed static gate (%d advisory note(s))", len(rep.PendingFindings)),
		}
		return
	}
	rep.Headline = LocalizedText{
		ZhCN: "通过全部静态准入检查",
		EnUS: "Passed all static gate checks",
	}
}

// ToDoctorFindings lists a ScanReport's results the way `plugin doctor` prints them.
func (r ScanReport) ToDoctorFindings() []DoctorFinding {
	var out []DoctorFinding
	hasManifestErr := false
	hasRedlineErr := false
	hasChecksumIssue := false
	for _, f := range r.HardFindings {
		if f.Check == "manifest" {
			hasManifestErr = true
		}
		if f.Check == "redline" {
			hasRedlineErr = true
		}
		if f.Check == "checksum" {
			hasChecksumIssue = true
		}
		out = append(out, DoctorFinding{
			Severity: "error",
			Check:    f.Check,
			Message:  f.Message,
		})
	}
	for _, f := range r.PendingFindings {
		if f.Check == "checksum" {
			hasChecksumIssue = true
		}
		if f.Check == "trust-unsigned" {
			// Keep doctor warn signal focused on actionable package hygiene.
			continue
		}
		out = append(out, DoctorFinding{
			Severity: "warn",
			Check:    f.Check,
			Message:  f.Message,
		})
	}
	if !hasManifestErr && r.PluginID != "" {
		out = append([]DoctorFinding{{
			Severity: "ok",
			Check:    "manifest",
			Message:  fmt.Sprintf("valid manifest %s@%s (tier=%s)", r.PluginID, r.Version, r.Tier),
		}}, out...)
	}
	if !hasRedlineErr && r.PluginID != "" {
		out = append(out, DoctorFinding{
			Severity: "ok",
			Check:    "redline",
			Message:  "no forbidden proprietary or secret files detected",
		})
	}
	if !hasChecksumIssue && r.PluginID != "" {
		out = append(out, DoctorFinding{
			Severity: "ok",
			Check:    "checksum",
			Message:  "SHA256SUMS verified",
		})
	}
	return out
}

// SummaryText renders the three-section human-readable risk report for CLI output
// or logs: (1) Hard Blockers, (2) Capabilities & Privileges, (3) Advisories & Binaries.
func (r ScanReport) SummaryText(locale string) string {
	isZh := strings.HasPrefix(strings.ToLower(locale), "zh")
	var b strings.Builder
	title := r.PluginID
	if r.Version != "" {
		title += "@" + r.Version
	}
	if title != "" {
		fmt.Fprintf(&b, "%s  [tier=%s trust=%s]\n", title, r.Tier, r.Trust)
	}
	fmt.Fprintf(&b, "%s\n", r.Headline.Get(locale))

	if len(r.HardFindings) > 0 {
		if isZh {
			b.WriteString("\n[1] 硬性拦截项（必须修复，禁止安装）:\n")
		} else {
			b.WriteString("\n[1] Hard Blockers (must fix; installation refused):\n")
		}
		for _, f := range r.HardFindings {
			msg := f.Localized.Get(locale)
			if msg == "" {
				msg = f.Message
			}
			if f.Target != "" {
				fmt.Fprintf(&b, "  - [%s] %s: %s\n", f.Check, f.Target, msg)
			} else {
				fmt.Fprintf(&b, "  - [%s] %s\n", f.Check, msg)
			}
		}
	}

	if r.NativeExecNotice.HasAny() || len(r.Capabilities) > 0 {
		if isZh {
			b.WriteString("\n[2] 能力与权限说明:\n")
		} else {
			b.WriteString("\n[2] Capabilities & Privileges:\n")
		}
		if r.NativeExecNotice.HasAny() {
			fmt.Fprintf(&b, "  ! %s\n", r.NativeExecNotice.Get(locale))
		}
		for _, capItem := range r.Capabilities {
			fmt.Fprintf(&b, "  - [%s] %s (%s): %s\n",
				strings.ToUpper(string(capItem.Level)),
				capItem.Title.Get(locale),
				capItem.ID,
				capItem.Summary.Get(locale))
			for _, ex := range capItem.Examples {
				fmt.Fprintf(&b, "      · %s\n", ex)
			}
			if capItem.ExtraCount > 0 {
				if isZh {
					fmt.Fprintf(&b, "      · …另有 %d 项已折叠\n", capItem.ExtraCount)
				} else {
					fmt.Fprintf(&b, "      · ...and %d more\n", capItem.ExtraCount)
				}
			}
		}
	}

	if len(r.PendingFindings) > 0 || len(r.Executables) > 0 {
		if isZh {
			b.WriteString("\n[3] 提示信息与可执行文件清单:\n")
		} else {
			b.WriteString("\n[3] Advisories & Executables:\n")
		}
		for _, f := range r.PendingFindings {
			msg := f.Localized.Get(locale)
			if msg == "" {
				msg = f.Message
			}
			fmt.Fprintf(&b, "  - [%s] %s\n", f.Check, msg)
		}
		for _, ex := range r.Executables {
			tag := "declared"
			if !ex.Declared {
				tag = "UNLISTED"
			}
			fmt.Fprintf(&b, "  - [%s] %s  sha256=%s\n", tag, ex.Path, ex.SHA256)
		}
	}

	return strings.TrimRight(b.String(), "\n")
}

func scanSVGActiveContent(text string) string {
	switch {
	case reSVGScriptTag.MatchString(text):
		return "<script> tag"
	case reSVGEventAttr.MatchString(text):
		return "inline on* event handler"
	case reSVGJavascriptURI.MatchString(text):
		return "javascript: URI"
	case reSVGForeignObject.MatchString(text):
		return "<foreignObject> element"
	default:
		return ""
	}
}

func scanScriptContent(text string, htmlMode bool) (hardHits []string, hasNetwork bool) {
	seen := map[string]bool{}
	add := func(label string) {
		if !seen[label] {
			seen[label] = true
			hardHits = append(hardHits, label)
		}
	}
	if reJSWailsGo.MatchString(text) {
		add("window.go host bridge access")
	}
	if reJSWailsRuntime.MatchString(text) {
		add("window.runtime host bridge access")
	}
	if !htmlMode {
		if reJSEval.MatchString(text) {
			add("eval()")
		}
		if reJSNewFunction.MatchString(text) || reJSFunctionCall.MatchString(text) {
			add("Function() dynamic code execution")
		}
		if reJSDocCookie.MatchString(text) {
			add("document.cookie access")
		}
		if reJSDocWrite.MatchString(text) {
			add("document.write()")
		}
		if reJSScriptTag.MatchString(text) || reJSCreateScript.MatchString(text) {
			add("dynamic <script> injection")
		}
		if reJSNetworkCall.MatchString(text) {
			hasNetwork = true
		}
	}
	return hardHits, hasNetwork
}

func nativeBoundary(m Manifest) (LocalizedText, LocalizedText) {
	if m.Sandbox == SandboxAppContainer {
		return LocalizedText{ZhCN: "受限沙盒（AppContainer）", EnUS: "Restricted Sandbox (AppContainer)"}, LocalizedText{ZhCN: "Windows AppContainer 限制程序直接访问用户文件及网络。宿主接口仍按已授权权限开放。", EnUS: "Windows AppContainer restricts direct file and network access. Approved host APIs remain available."}
	}
	return LocalizedText{ZhCN: "完整用户权限（文件和网络）", EnUS: "Full User Permissions (files & network)"}, LocalizedText{ZhCN: "原生进程拥有当前账户的文件和网络权限，包括 Windows 用户文件。下列权限仅限制宿主接口。", EnUS: "Native code runs with your account’s file and network access. Listed permissions govern only host APIs."}
}

func buildCapabilityItems(m Manifest, tier Tier, execs []ExecutableFile, netHits []string) []CapabilityItem {
	var items []CapabilityItem

	if tier == TierL3 {
		var exList []string
		for _, e := range execs {
			if e.Declared {
				short := e.SHA256
				if len(short) > 16 {
					short = short[:16] + "…"
				}
				exList = append(exList, fmt.Sprintf("%s (sha256: %s)", e.Path, short))
			}
		}
		capped, extra := capExamples(exList, maxCapExamples)
		title, summary := nativeBoundary(m)
		items = append(items, CapabilityItem{
			ID:    "native:sidecar",
			Level: PermHigh,
			Title: title, Summary: summary,
			Examples:   capped,
			ExtraCount: extra,
		})
	}

	uiScriptPaths := collectUIScriptPaths(m)
	for _, rawPerm := range m.Permissions {
		perm := strings.TrimSpace(rawPerm)
		if perm == "" {
			continue
		}
		lvl := ClassifyPermission(perm)
		if lvl == PermForbidden {
			continue
		}
		title, summary := describePermission(perm)
		var examples []string
		switch {
		case perm == PermRawLaunchArgs:
			examples = m.rawStrings()
		case perm == "ui:script":
			examples = uiScriptPaths
		case strings.HasPrefix(perm, "net:"):
			examples = append(examples, strings.TrimPrefix(perm, "net:"))
			examples = append(examples, netHits...)
		case perm == "driver:vm":
			for _, d := range m.Contributes.GuestDrivers {
				examples = append(examples, d.ID)
			}
		case perm == "runtime:provider":
			for _, rk := range m.Contributes.RuntimeKinds {
				examples = append(examples, rk.Kind)
			}
		}
		capped, extra := capExamples(examples, maxCapExamples)
		if perm == PermRawLaunchArgs {
			capped, extra = examples, 0
		}
		items = append(items, CapabilityItem{
			ID:         perm,
			Level:      lvl,
			Title:      title,
			Summary:    summary,
			Examples:   capped,
			ExtraCount: extra,
		})
	}

	sort.SliceStable(items, func(i, j int) bool {
		return permRank(items[i].Level) > permRank(items[j].Level)
	})
	return items
}

func collectUIScriptPaths(m Manifest) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = normalizeRel(p)
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	add(m.Entry.UIScript)
	for _, th := range m.Contributes.Themes {
		add(th.UIScript)
	}
	return out
}

func capExamples(items []string, limit int) ([]string, int) {
	if len(items) == 0 {
		return nil, 0
	}
	if len(items) <= limit {
		return append([]string(nil), items...), 0
	}
	return append([]string(nil), items[:limit]...), len(items) - limit
}

func permRank(lvl PermissionLevel) int {
	switch lvl {
	case PermHigh:
		return 3
	case PermMedium:
		return 2
	case PermLow:
		return 1
	default:
		return 0
	}
}

func normalizeRel(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = filepath.ToSlash(filepath.Clean(p))
	p = strings.TrimPrefix(p, "./")
	if p == "." {
		return ""
	}
	return p
}

func inRelDir(rel, dir string) bool {
	if dir == "" {
		return false
	}
	lr := strings.ToLower(rel)
	ld := strings.ToLower(dir)
	return lr == ld || strings.HasPrefix(lr, ld+"/")
}

func isRedlineTextExt(ext string) bool {
	switch ext {
	case ".json", ".toml", ".txt", ".md", ".yaml", ".yml", ".js", ".mjs", ".cjs", ".svg", ".html", ".htm", ".css":
		return true
	default:
		return false
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
