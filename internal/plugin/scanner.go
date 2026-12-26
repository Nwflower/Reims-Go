package plugin

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ScanSeverity classifies risk findings into three actionable buckets:
//   - "hard":       Violates packaging/security redlines; cannot be bypassed by confirmation.
//   - "capability": Legitimate declared capability or native execution boundary explained in plain language.
//   - "pending":    Non-blocking advisories (e.g. missing SHA256SUMS in dev mode, unsigned community build, UI contract drift).
const (
	ScanSeverityHard       = "hard"
	ScanSeverityCapability = "capability"
	ScanSeverityPending    = "pending"
)

const (
	maxScanTextBytes = 8 << 20 // 8 MiB cap per scanned text asset
	maxCapExamples   = 3       // Fold evidence lists past 3 items ("…and N more")
)

// ForbiddenBinaryExtensions enumerates native executable, dynamic library, and
// OS script extensions that are strictly forbidden in L1/L4 packages and
// must be explicitly declared in L3 packages.
var ForbiddenBinaryExtensions = map[string]bool{
	".exe":   true,
	".dll":   true,
	".com":   true,
	".scr":   true,
	".pif":   true,
	".cpl":   true,
	".msi":   true,
	".msp":   true,
	".sys":   true,
	".drv":   true,
	".ocx":   true,
	".bat":   true,
	".cmd":   true,
	".ps1":   true,
	".psm1":  true,
	".psd1":  true,
	".vbs":   true,
	".vbe":   true,
	".jse":   true,
	".wsf":   true,
	".wsh":   true,
	".hta":   true,
	".lnk":   true,
	".url":   true,
	".reg":   true,
	".jar":   true,
	".so":    true,
	".dylib": true,
	".pyd":   true,
	".node":  true,
}

// ScanFinding is one concrete issue discovered by the static risk scanner.
type ScanFinding struct {
	Severity  string        `json:"severity"` // "hard" | "capability" | "pending"
	Check     string        `json:"check"`
	Target    string        `json:"target,omitempty"`
	Message   string        `json:"message"`
	Localized LocalizedText `json:"localized,omitempty"`
}

// ExecutableFile records a native binary or OS script discovered in a package.
type ExecutableFile struct {
	Path      string `json:"path"`
	SHA256    string `json:"sha256"`
	Declared  bool   `json:"declared"`
	SizeBytes int64  `json:"size_bytes"`
}

// CapabilityItem presents one declared permission or execution boundary in
// plain, user-readable language with capped concrete evidence examples.
type CapabilityItem struct {
	ID         string          `json:"id"`
	Level      PermissionLevel `json:"level"`
	Title      LocalizedText   `json:"title"`
	Summary    LocalizedText   `json:"summary"`
	Examples   []string        `json:"examples,omitempty"`
	ExtraCount int             `json:"extra_count,omitempty"`
}

// ScanOptions configures ScanDirectory / ScanArchive.
type ScanOptions struct {
	Contract         *UIContract
	Keyring          []SigningKey
	RequireChecksums bool
}

// ScanReport is the unified static risk & gate report shared by `plugin doctor`,
// transactional `InstallArchive`, CLI summaries, and GUI inspection dialogs.
type ScanReport struct {
	PluginID         string           `json:"plugin_id,omitempty"`
	Version          string           `json:"version,omitempty"`
	Name             LocalizedText    `json:"name,omitempty"`
	Tier             Tier             `json:"tier,omitempty"`
	Trust            TrustLevel       `json:"trust,omitempty"`
	Publisher        string           `json:"publisher,omitempty"`
	License          string           `json:"license,omitempty"`
	Passed           bool             `json:"passed"`
	HardBlocked      bool             `json:"hard_blocked"`
	NeedsApproval    bool             `json:"needs_approval"`
	Headline         LocalizedText    `json:"headline"`
	NativeExecNotice LocalizedText    `json:"native_exec_notice,omitempty"`
	HardFindings     []ScanFinding    `json:"hard_findings,omitempty"`
	Capabilities     []CapabilityItem `json:"capabilities,omitempty"`
	PendingFindings  []ScanFinding    `json:"pending_findings,omitempty"`
	Executables      []ExecutableFile `json:"executables,omitempty"`
}

// ScanArchive extracts archivePath into a temporary directory under tmpParentDir
// (e.g. `<DataRoot>/plugins/tmp`, never system `%TEMP%` unless explicitly passed
// by caller) and runs ScanDirectory with RequireChecksums=true.
func ScanArchive(archivePath, tmpParentDir, hostVersion string, opts ScanOptions) (ScanReport, error) {
	if tmpParentDir == "" {
		return ScanReport{}, fmt.Errorf("tmpParentDir is required for ScanArchive")
	}
	if err := os.MkdirAll(tmpParentDir, 0o755); err != nil {
		return ScanReport{}, err
	}
	stageDir, err := os.MkdirTemp(tmpParentDir, "scan-*")
	if err != nil {
		return ScanReport{}, err
	}
	defer os.RemoveAll(stageDir)

	if err := extractPluginZip(archivePath, stageDir); err != nil {
		rep := ScanReport{
			Passed:      false,
			HardBlocked: true,
			HardFindings: []ScanFinding{{
				Severity: ScanSeverityHard,
				Check:    "archive",
				Target:   filepath.Base(archivePath),
				Message:  err.Error(),
				Localized: LocalizedText{
					ZhCN: "插件压缩包结构非法或超出安全限制：" + err.Error(),
					EnUS: "Plugin archive failed safety extraction: " + err.Error(),
				},
			}},
		}
		finalizeScanReport(&rep)
		return rep, nil
	}
	opts.RequireChecksums = true
	return ScanDirectory(stageDir, hostVersion, opts), nil
}

// packageScan is one ScanDirectory run.
type packageScan struct {
	dir            string
	opts           ScanOptions
	m              Manifest
	rep            ScanReport
	rejectUnsigned bool
	rawManifest    []byte
	verifiedHashes map[string]string

	sidecar    string // declared entries, normalized
	panelDir   string
	panelFiles map[string]bool
	hasNetPerm bool
	themeCSS   map[string]bool // stylesheets checked with their theme
	netScripts []string        // scripts that use a declared net permission
}

func (s *packageScan) hard(check, target, msg string, zh, en string) {
	s.rep.HardFindings = append(s.rep.HardFindings, ScanFinding{
		Severity:  ScanSeverityHard,
		Check:     check,
		Target:    target,
		Message:   msg,
		Localized: LocalizedText{ZhCN: zh, EnUS: en},
	})
}

func (s *packageScan) pending(check, target, msg string, zh, en string) {
	s.rep.PendingFindings = append(s.rep.PendingFindings, ScanFinding{
		Severity:  ScanSeverityPending,
		Check:     check,
		Target:    target,
		Message:   msg,
		Localized: LocalizedText{ZhCN: zh, EnUS: en},
	})
}

// ScanDirectory performs a comprehensive static risk and policy scan on a plugin
// directory (unpacked archive, installed package, or dev-linked directory).
func ScanDirectory(dir, hostVersion string, opts ScanOptions) ScanReport {
	s := packageScan{dir: dir, opts: opts}
	_, report := s.verify(hostVersion)
	return report
}

// verify returns a package only when all hard checks pass. Its entry path is
// relative until the staged package has been moved to its final directory.
func (s *packageScan) verify(hostVersion string) (*VerifiedPackage, ScanReport) {
	s.rep.Trust = TrustCommunity
	s.themeCSS = map[string]bool{}
	raw, err := os.ReadFile(filepath.Join(s.dir, "plugin.json"))
	if err != nil {
		s.hard("manifest", "plugin.json", "cannot read plugin.json: "+err.Error(),
			"缺少或无法读取 plugin.json 清单文件",
			"Cannot read plugin.json manifest")
		finalizeScanReport(&s.rep)
		return nil, s.rep
	}
	s.rawManifest = raw
	s.m, s.rep.PendingFindings, err = decodeManifest(raw)
	if err != nil {
		s.hard("manifest", "plugin.json", "invalid plugin.json JSON: "+err.Error(),
			"plugin.json 格式无效："+err.Error(),
			"Invalid plugin.json JSON: "+err.Error())
		finalizeScanReport(&s.rep)
		return nil, s.rep
	}

	s.rep.PluginID = s.m.ID
	s.rep.Version = s.m.Version
	s.rep.Name = s.m.Name
	s.rep.Tier = s.m.InferTier(false)
	s.rep.Publisher = s.m.Publisher
	s.rep.License = s.m.License

	if err := ValidateManifest(s.m, hostVersion, false); err != nil {
		s.hard("manifest", "plugin.json", err.Error(),
			"清单校验未通过："+err.Error(),
			"Manifest validation failed: "+err.Error())
	}
	s.rep.PendingFindings = append(s.rep.PendingFindings, ContractFindings(s.m, nil)...)

	// Build normalized sets of declared entries.
	s.sidecar = normalizeRel(s.m.Entry.Sidecar)
	s.panelDir = normalizeRel(s.m.Entry.PanelDir)
	s.panelFiles = make(map[string]bool)
	for _, p := range s.m.Permissions {
		if strings.HasPrefix(strings.TrimSpace(p), "net:") {
			s.hasNetPerm = true
			break
		}
	}

	s.checkEntries()
	s.checkThemes()
	s.checkFiles()
	s.checkLocales()

	// Build plain-language capability explanations & L3 native boundary notice (§7.2).
	s.rep.Capabilities = buildCapabilityItems(s.m, s.rep.Tier, s.rep.Executables, s.netScripts)
	if s.rep.Tier == TierL3 {
		s.rep.NativeExecNotice = LocalizedText{
			ZhCN: "此插件包含原生可执行程序（L3 Sidecar），启动后将以当前 Windows 账户完整权限运行。静态扫描只能核对清单完整性与哈希，无法证明原生二进制内部行为安全，请务必核对作者来源与 SHA-256。",
			EnUS: "This plugin ships a native executable (L3 Sidecar) that runs with full current Windows user privileges. Static scanning verifies manifest integrity and hashes only and cannot prove native binary safety; verify publisher provenance and SHA-256 before enabling.",
		}
	}
	entry, _, entryHash, err := resolveManifestEntry(s.m, s.dir, true, s.verifiedHashes)
	if err != nil {
		s.hard("missing-entry", "", err.Error(), "入口校验失败："+err.Error(), err.Error())
	}
	s.rep.NeedsApproval = computeNeedsApproval(s.m, s.rep.Trust, nil, "", entryHash)

	finalizeScanReport(&s.rep)
	if s.rep.HardBlocked {
		return nil, s.rep
	}
	return &VerifiedPackage{
		Manifest: s.m, InstallDir: s.dir, EntryPath: entry, EntryHash: entryHash,
		Trust: s.rep.Trust, signatureTrust: s.rep.Trust,
	}, s.rep
}

// checkEntries verifies that the declared entries exist on disk.
func (s *packageScan) checkEntries() {
	checkEntryFile := func(label, rel string, expectDir bool) {
		if strings.TrimSpace(rel) == "" {
			return
		}
		full, jErr := safeJoin(s.dir, rel)
		if jErr != nil {
			s.hard("missing-entry", rel, fmt.Sprintf("invalid %s path %q: %v", label, rel, jErr),
				fmt.Sprintf("声明的入口路径 %s 非法：%v", rel, jErr),
				fmt.Sprintf("Declared %s path %q is invalid: %v", label, rel, jErr))
			return
		}
		st, sErr := os.Stat(full)
		if sErr != nil {
			s.hard("missing-entry", rel, fmt.Sprintf("declared %s %q is missing", label, rel),
				fmt.Sprintf("清单声明的入口 %s 不存在", rel),
				fmt.Sprintf("Declared %s %q is missing from package", label, rel))
			return
		}
		if expectDir && !st.IsDir() {
			s.hard("missing-entry", rel, fmt.Sprintf("declared %s %q is not a directory", label, rel),
				fmt.Sprintf("清单声明的目录入口 %s 不是目录", rel),
				fmt.Sprintf("Declared %s %q is not a directory", label, rel))
		} else if !expectDir && st.IsDir() {
			s.hard("missing-entry", rel, fmt.Sprintf("declared %s %q is a directory, expected file", label, rel),
				fmt.Sprintf("清单声明的文件入口 %s 是目录而非文件", rel),
				fmt.Sprintf("Declared %s %q is a directory, expected a file", label, rel))
		}
	}
	if s.m.Icon != nil && strings.TrimSpace(s.m.Icon.SVG) != "" && !IsInlineSVG(s.m.Icon.SVG) {
		rel := s.m.Icon.SVG
		checkEntryFile("icon.svg", rel, false)
		if full, jErr := safeJoin(s.dir, rel); jErr == nil {
			if st, sErr := os.Stat(full); sErr == nil && !st.IsDir() {
				if st.Size() > maxPluginIconSVGBytes {
					s.hard("invalid-icon", rel, fmt.Sprintf("icon.svg exceeds %d bytes (%d bytes)", maxPluginIconSVGBytes, st.Size()),
						fmt.Sprintf("插件图标 %s 超过 %d 字节上限", rel, maxPluginIconSVGBytes),
						fmt.Sprintf("Plugin icon %q exceeds the %d-byte limit", rel, maxPluginIconSVGBytes))
				} else if data, rErr := os.ReadFile(full); rErr != nil {
					s.hard("invalid-icon", rel, fmt.Sprintf("failed to read icon.svg: %v", rErr),
						fmt.Sprintf("无法读取插件图标 %s：%v", rel, rErr),
						fmt.Sprintf("Failed to read plugin icon %q: %v", rel, rErr))
				} else if _, vErr := SanitizePluginIconSVG(data); vErr != nil {
					s.hard("invalid-icon", rel, fmt.Sprintf("invalid icon.svg: %v", vErr),
						fmt.Sprintf("插件图标 %s 格式无效：%v", rel, vErr),
						fmt.Sprintf("Plugin icon %q is invalid: %v", rel, vErr))
				}
			}
		}
	}
	checkEntryFile("entry.sidecar", s.m.Entry.Sidecar, false)
	checkEntryFile("entry.uiScript", s.m.Entry.UIScript, false)
	checkEntryFile("entry.panelDir", s.m.Entry.PanelDir, true)
	for _, entry := range ManifestL4Entries(s.m) {
		s.panelFiles[entry.Entry] = true
		if err := s.m.checkL4File(s.dir, entry.Entry); err != nil {
			s.hard("missing-entry", entry.Entry, fmt.Sprintf("invalid %s entry %q: %v", entry.Kind, entry.Entry, err),
				fmt.Sprintf("清单声明的入口 %s 无效：%v", entry.Entry, err),
				fmt.Sprintf("Invalid %s entry %q: %v", entry.Kind, entry.Entry, err))
		}
	}
}

func (s *packageScan) checkThemes() {
	for _, th := range s.m.Contributes.Themes {
		if th.Stylesheet != "" {
			s.themeCSS[normalizeRel(th.Stylesheet)] = true
		}
		if err := ValidateThemeContribution(th, s.dir); err != nil {
			s.hard("theme-css", th.Stylesheet, err.Error(),
				"主题样式或资源未通过安全校验："+err.Error(),
				"Theme stylesheet or asset failed safety validation: "+err.Error())
		}
		if th.Stylesheet != "" && s.opts.Contract != nil {
			if cssPath, jErr := safeJoin(s.dir, th.Stylesheet); jErr == nil {
				if cssBytes, rErr := os.ReadFile(cssPath); rErr == nil {
					for _, issue := range CheckCSSAgainstContract(string(cssBytes), *s.opts.Contract) {
						s.pending("ui-contract", th.Stylesheet, issue,
							fmt.Sprintf("主题样式 %s 存在 UI 契约提示：%s", th.Stylesheet, issue),
							fmt.Sprintf("Theme CSS %s UI contract advisory: %s", th.Stylesheet, issue))
					}
				}
			}
		}
	}
}

func (s *packageScan) checkFiles() {
	var walkFiles []string
	err := filepath.Walk(s.dir, func(p string, info os.FileInfo, wErr error) error {
		if wErr != nil || info.IsDir() {
			return wErr
		}
		rel, rErr := filepath.Rel(s.dir, p)
		if rErr != nil {
			return rErr
		}
		walkFiles = append(walkFiles, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		s.hard("files", "", err.Error(), "无法遍历插件文件："+err.Error(), err.Error())
	}
	sort.Strings(walkFiles)
	s.checkChecksums(walkFiles)
	for _, rel := range walkFiles {
		s.checkFile(rel)
	}
}

// checkFile looks for redlines, executables, SVG scripts, and unsafe CSS and JS.
func (s *packageScan) checkFile(rel string) {
	full := filepath.Join(s.dir, filepath.FromSlash(rel))
	info, sErr := os.Stat(full)
	if sErr != nil || info.IsDir() {
		return
	}
	lowName := strings.ToLower(info.Name())
	ext := strings.ToLower(filepath.Ext(lowName))

	for _, pat := range ForbiddenMarketPatterns {
		if strings.Contains(lowName, pat) {
			s.hard("redline", rel, fmt.Sprintf("forbidden proprietary file detected (%s)", rel),
				fmt.Sprintf("检测到禁止分发的专有系统文件：%s", rel),
				fmt.Sprintf("Forbidden proprietary file detected: %s", rel))
		}
	}
	if info.Size() <= 256*1024 && isRedlineTextExt(ext) {
		b := s.rawManifest
		if rel != "plugin.json" {
			b, _ = os.ReadFile(full)
		}
		if containsForbiddenSMCKey(strings.ToLower(string(b))) {
			s.hard("redline", rel, fmt.Sprintf("forbidden Apple SMC OSK detected in %s", rel),
				fmt.Sprintf("在 %s 中检测到禁止分发的 Apple SMC OSK 密钥", rel),
				fmt.Sprintf("Forbidden Apple SMC OSK detected in %s", rel))
		}
	}

	if ForbiddenBinaryExtensions[ext] {
		sum := s.verifiedHashes[rel]
		if sum == "" {
			sum, _ = fileSHA256Hex(full)
		}
		declared := s.rep.Tier == TierL3 && s.sidecar != "" && strings.EqualFold(rel, s.sidecar)
		s.rep.Executables = append(s.rep.Executables, ExecutableFile{
			Path:      rel,
			SHA256:    sum,
			Declared:  declared,
			SizeBytes: info.Size(),
		})
		if !declared {
			if s.rep.Tier == TierL3 {
				s.hard("unlisted-executable", rel,
					fmt.Sprintf("unlisted executable or script %q not declared in manifest", rel),
					fmt.Sprintf("包含未在清单中声明的可执行文件或脚本：%s", rel),
					fmt.Sprintf("Unlisted executable or script not declared in manifest: %s", rel))
			} else {
				s.hard("forbidden-binary", rel,
					fmt.Sprintf("executable or OS script %q is forbidden in %s plugin packages", rel, s.rep.Tier),
					fmt.Sprintf("%s 类型插件禁止夹带可执行文件或系统脚本：%s", s.rep.Tier, rel),
					fmt.Sprintf("Executable or OS script %q is forbidden in %s packages", rel, s.rep.Tier))
			}
		}
	}

	if ext == ".svg" && info.Size() <= maxScanTextBytes {
		if b, rErr := os.ReadFile(full); rErr == nil {
			if reason := scanSVGActiveContent(string(b)); reason != "" {
				s.hard("svg-script", rel, fmt.Sprintf("unsafe active content in SVG %s: %s", rel, reason),
					fmt.Sprintf("SVG 文件 %s 包含被禁止的脚本或事件属性（%s）", rel, reason),
					fmt.Sprintf("SVG file %s contains forbidden active content (%s)", rel, reason))
			}
		}
	}

	if ext == ".css" && !s.themeCSS[rel] && !inRelDir(rel, s.panelDir) && info.Size() <= maxScanTextBytes {
		if b, rErr := os.ReadFile(full); rErr == nil {
			if err := ValidateThemeCSSSafety(string(b), filepath.Dir(full)); err != nil {
				s.hard("theme-css", rel, fmt.Sprintf("unsafe CSS %s: %v", rel, err),
					fmt.Sprintf("样式文件 %s 未通过安全校验：%v", rel, err),
					fmt.Sprintf("Stylesheet %s failed safety check: %v", rel, err))
			}
		}
	}

	if (ext == ".js" || ext == ".mjs" || ext == ".cjs") && info.Size() <= maxScanTextBytes {
		if b, rErr := os.ReadFile(full); rErr == nil {
			hits, hasNet := scanScriptContent(string(b), false)
			for _, hit := range hits {
				s.hard("ui-script", rel, fmt.Sprintf("forbidden JS pattern (%s) in %s", hit, rel),
					fmt.Sprintf("脚本 %s 包含被禁止的宿主逃逸或动态执行语句（%s）", rel, hit),
					fmt.Sprintf("Script %s contains forbidden host-escape or dynamic-eval pattern (%s)", rel, hit))
			}
			if hasNet {
				if !s.hasNetPerm {
					s.hard("ui-script-undeclared-net", rel,
						fmt.Sprintf("script %s calls network APIs without declaring any net:<host> permission", rel),
						fmt.Sprintf("脚本 %s 调用了网络接口，但清单未声明 net:<host> 权限", rel),
						fmt.Sprintf("Script %s calls network APIs without declaring any net:<host> permission", rel))
				} else {
					s.netScripts = append(s.netScripts, rel)
				}
			}
		}
	}
	if (ext == ".html" || ext == ".htm") && (s.panelFiles[rel] || inRelDir(rel, s.panelDir)) && info.Size() <= maxScanTextBytes {
		if b, rErr := os.ReadFile(full); rErr == nil {
			hits, _ := scanScriptContent(string(b), true)
			for _, hit := range hits {
				s.hard("panel-html", rel, fmt.Sprintf("forbidden host-escape pattern (%s) in panel %s", hit, rel),
					fmt.Sprintf("面板页面 %s 包含被禁止的宿主逃逸语句（%s）", rel, hit),
					fmt.Sprintf("Panel HTML %s contains forbidden host-escape pattern (%s)", rel, hit))
			}
		}
	}
}

func (s *packageScan) checkChecksums(files []string) {
	sumsPath := filepath.Join(s.dir, "SHA256SUMS")
	if sumsRaw, sErr := os.ReadFile(sumsPath); sErr == nil {
		if err := s.verifyDirSHA256Sums(sumsRaw, files); err != nil {
			s.hard("checksum", "SHA256SUMS", err.Error(),
				"SHA256SUMS 完整性校验失败："+err.Error(),
				"SHA256SUMS integrity verification failed: "+err.Error())
		}
		if sigRaw, sigErr := os.ReadFile(filepath.Join(s.dir, "SHA256SUMS.sig")); sigErr == nil {
			if len(s.opts.Keyring) > 0 {
				t, vErr := verifyEd25519Signature(sumsRaw, sigRaw, s.opts.Keyring)
				if vErr != nil {
					s.hard("signature", "SHA256SUMS.sig", "invalid package signature: "+vErr.Error(),
						"插件签名验证失败："+vErr.Error(),
						"Plugin signature verification failed: "+vErr.Error())
				} else {
					s.rep.Trust = t
				}
			} else if s.rejectUnsigned {
				s.hard("signature", "SHA256SUMS.sig", "package signature present but no trusted keyring configured",
					"未配置可信签名密钥", "No trusted signing keys configured")
			}
		} else if !errors.Is(sigErr, os.ErrNotExist) {
			s.hard("signature", "SHA256SUMS.sig", sigErr.Error(), "无法读取签名："+sigErr.Error(), sigErr.Error())
		} else if s.rejectUnsigned && len(s.opts.Keyring) > 0 {
			s.hard("signature", "SHA256SUMS.sig", "unsigned plugin package rejected by policy",
				"插件包缺少必需的签名", "Package signature required")
		}
	} else if s.opts.RequireChecksums {
		s.hard("checksum", "SHA256SUMS", "package missing SHA256SUMS",
			"分发压缩包缺少必需的 SHA256SUMS 校验文件",
			"Distribution package is missing required SHA256SUMS file")
	} else {
		s.pending("checksum", "SHA256SUMS", "SHA256SUMS absent (acceptable in dev link mode; required for .zip distribution)",
			"未包含 SHA256SUMS（本地开发链接可忽略，打包分发 .zip 时必需）",
			"SHA256SUMS absent (acceptable in dev link mode; required for .zip distribution)")
	}

	if s.rep.Trust == TrustCommunity {
		s.pending("trust-unsigned", "", "community package is not signed by an official or verified market key",
			"社区插件未携带官方或已审核签名，请仅安装来自可信作者的插件包",
			"Community package is not signed by an official or verified key; install only from authors you trust")
	}
}

func (s *packageScan) checkLocales() {
	if strings.TrimSpace(s.m.L10n) != "" {
		if err := validatePluginL10nDir(s.m.L10n, s.dir); err != nil {
			s.hard("l10n", s.m.L10n, err.Error(),
				"插件本地化目录校验失败："+err.Error(),
				"Plugin l10n directory validation failed: "+err.Error())
		}
	}
	if len(s.m.Contributes.Locales) > 0 {
		if _, locFindings, cErr := checkLocalePack(s.dir, s.m); cErr == nil {
			for _, lf := range locFindings {
				if lf.Severity == "error" {
					s.hard("locale", lf.Check, lf.Message,
						"语言包校验错误："+lf.Message,
						"Language pack validation error: "+lf.Message)
				} else if lf.Severity == "warn" {
					s.pending("locale", lf.Check, lf.Message,
						"语言包提示："+lf.Message,
						"Language pack advisory: "+lf.Message)
				}
			}
		} else {
			for _, lc := range s.m.Contributes.Locales {
				if err := ValidateLocaleContribution(lc, s.dir); err != nil {
					s.hard("locale", lc.Locale, err.Error(),
						fmt.Sprintf("语言包 %s 校验失败：%v", lc.Locale, err),
						fmt.Sprintf("Locale %s validation failed: %v", lc.Locale, err))
				}
			}
		}
	}
}
