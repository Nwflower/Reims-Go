package i18n

import (
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBilingualCatalog(t *testing.T) {
	if got := Normalize("zh_CN.UTF-8"); got != ZhCN {
		t.Fatalf("expected zh-CN, got %s", got)
	}
	if got := Normalize("en_US.UTF-8"); got != EnUS {
		t.Fatalf("expected en-US, got %s", got)
	}
	zhStep := T(ZhCN, "vm.install_guide.step1")
	enStep := T(EnUS, "vm.install_guide.step1")
	if !strings.Contains(zhStep, "磁盘工具") {
		t.Fatalf("zh step should reference Simplified Chinese macOS UI, got %q", zhStep)
	}
	if !strings.Contains(enStep, "Disk Utility") {
		t.Fatalf("en step should reference English macOS UI, got %q", enStep)
	}
}

func TestCatalogKeyAndICUPlaceholderParity(t *testing.T) {
	ensureCatalog()
	zh := catalog[ZhCN]
	en := catalog[EnUS]
	if len(zh) == 0 {
		t.Fatal("generated catalog is empty")
	}
	for k, zhVal := range zh {
		enVal, ok := en[k]
		if !ok {
			t.Errorf("key %q exists in zh-CN but missing in en-US", k)
			continue
		}
		_, zhVars, zErr := ParseICU(zhVal)
		if zErr != nil {
			t.Errorf("zh-CN key %q invalid ICU: %v", k, zErr)
			continue
		}
		_, enVars, eErr := ParseICU(enVal)
		if eErr != nil {
			t.Errorf("en-US key %q invalid ICU: %v", k, eErr)
			continue
		}
		if !reflect.DeepEqual(zhVars, enVars) {
			t.Errorf("ICU vars mismatch for %q: zh=%v en=%v", k, zhVars, enVars)
		}
	}
	for k := range en {
		if _, ok := zh[k]; !ok {
			t.Errorf("key %q exists in en-US but missing in zh-CN", k)
		}
	}
}

func TestDetectPrecedenceAutoAndDynamicPluginMatch(t *testing.T) {
	old := osLocaleFn
	t.Cleanup(func() {
		osLocaleFn = old
		SetPluginCatalogs(nil)
	})

	t.Setenv("REIMS_GO_LANG", "")
	t.Setenv("LC_ALL", "")
	t.Setenv("LANG", "")

	osLocaleFn = func() string { return "en-US" }
	if got := Detect(); got != EnUS {
		t.Fatalf("OS en-US -> %s, want en-US", got)
	}
	osLocaleFn = func() string { return "ja-JP" }
	if raw := DetectOSLocaleTag(); raw != Locale("ja-JP") {
		t.Fatalf("DetectOSLocaleTag(ja-JP) = %q, want ja-JP", raw)
	}
	// Without a ja-JP language pack installed, EffectiveLocale(Auto) falls back to en-US.
	if got := Detect(); got != EnUS {
		t.Fatalf("OS ja-JP without pack -> %s, want en-US", got)
	}
	// Installing a ja-JP language pack automatically activates ja-JP in Auto mode!
	SetPluginCatalogs(map[Locale]PluginCatalog{
		Locale("ja-JP"): {Fallback: EnUS, Messages: map[string]string{"doctor.os": "OS"}},
		Locale("zh-TW"): {Fallback: ZhCN, Messages: map[string]string{"doctor.os": "作業系統"}},
	})
	if got := EffectiveLocale(Auto); got != Locale("ja-JP") {
		t.Fatalf("OS ja-JP with pack -> %s, want ja-JP", got)
	}

	// OS zh-HK matches installed zh-TW pack via CLDR regional affinity!
	osLocaleFn = func() string { return "zh-HK" }
	if got := EffectiveLocale(Auto); got != Locale("zh-TW") {
		t.Fatalf("OS zh-HK with zh-TW pack -> %s, want zh-TW", got)
	}

	SetPluginCatalogs(nil)
	osLocaleFn = func() string { return "zh-TW" }
	if got := Detect(); got != ZhCN {
		t.Fatalf("OS zh-TW without pack -> %s, want zh-CN", got)
	}
	osLocaleFn = func() string { return "" }
	if got := Detect(); got != ZhCN {
		t.Fatalf("OS empty -> %s, want zh-CN", got)
	}

	osLocaleFn = func() string { return "zh-CN" }
	t.Setenv("LANG", "en_US.UTF-8")
	if got := Detect(); got != EnUS {
		t.Fatalf("LANG env override -> %s, want en-US", got)
	}
	t.Setenv("REIMS_GO_LANG", "zh-CN")
	if got := Detect(); got != ZhCN {
		t.Fatalf("REIMS_GO_LANG override -> %s, want zh-CN", got)
	}
}

func TestParseLocaleAndResolve(t *testing.T) {
	cases := []struct {
		in   string
		want Locale
		ok   bool
	}{
		{"zh_CN.UTF-8", ZhCN, true},
		{"zh-Hans", ZhCN, true},
		{"en_US.UTF-8", EnUS, true},
		{"en-xa", EnXA, true},
		{"ja_jp", Locale("ja-JP"), true},
		{"zh-tw", Locale("zh-TW"), true},
		{"zh-sg", Locale("zh-SG"), true},
		{"zh-hant-hk", Locale("zh-Hant-HK"), true},
		{"ko", Locale("ko"), true},
		{"auto", "", false},
		{"", "", false},
		{"../evil", "", false},
		{"123-45", "", false},
	}
	for _, tc := range cases {
		got, ok := ParseLocale(tc.in)
		if ok != tc.ok || got != tc.want {
			t.Errorf("ParseLocale(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
	if pref := ParsePreference("auto"); pref != Auto {
		t.Fatalf("ParsePreference(auto) = %q, want auto", pref)
	}
	if got := ResolveLocale("ja-JP"); got != Locale("ja-JP") {
		t.Fatalf("ResolveLocale(ja-JP) = %q, want ja-JP", got)
	}
	if got := ResolveLocale("invalid/tag"); got != ZhCN {
		t.Fatalf("ResolveLocale(invalid/tag) = %q, want zh-CN", got)
	}
}

func TestMultiHopFallbackAndFaultIsolation(t *testing.T) {
	t.Cleanup(func() { SetPluginCatalogs(nil) })

	SetPluginCatalogs(map[Locale]PluginCatalog{
		Locale("zh-MO"): {
			Fallback: Locale("zh-HK"),
			Messages: map[string]string{
				"doctor.title": "澳門環境檢查",
				// Deliberately broken ICU brace & unknown variable to test fault isolation
				"runtime.installed":  "已安裝 {brokenUnclosed",
				"vm.already_running": "{typoUnknownVar} 運行中",
			},
		},
		Locale("zh-HK"): {
			Fallback: Locale("zh-TW"),
			Messages: map[string]string{
				"doctor.cpu": "處理器與核心拓撲（香港）",
			},
		},
		Locale("zh-TW"): {
			Fallback: ZhCN,
			Messages: map[string]string{
				"doctor.os":          "作業系統",
				"runtime.installed":  "已安裝可攜式執行環境：{commit} -> {dir}",
				"vm.already_running": "{name} 正在執行中",
			},
		},
	})

	// Hop 0: zh-MO
	if got := T(Locale("zh-MO"), "doctor.title"); got != "澳門環境檢查" {
		t.Fatalf("hop 0 = %q", got)
	}
	// Hop 1: zh-HK
	if got := T(Locale("zh-MO"), "doctor.cpu"); got != "處理器與核心拓撲（香港）" {
		t.Fatalf("hop 1 = %q", got)
	}
	// Hop 2: zh-TW
	if got := T(Locale("zh-MO"), "doctor.os"); got != "作業系統" {
		t.Fatalf("hop 2 = %q", got)
	}
	// Hop 3: zh-CN built-in
	if got := T(Locale("zh-MO"), "doctor.ram"); got != "宿主机内存" {
		t.Fatalf("hop 3 = %q", got)
	}
	// Fault isolation: broken zh-MO template falls back cleanly to zh-TW!
	if got := M(Locale("zh-MO"), "runtime.installed", Vars{"commit": "abc1234", "dir": "D:\\rt"}); got != "已安裝可攜式執行環境：abc1234 -> D:\\rt" {
		t.Fatalf("fault isolation syntax = %q", got)
	}
	if got := M(Locale("zh-MO"), "vm.already_running", Vars{"name": "sequoia"}); got != "sequoia 正在執行中" {
		t.Fatalf("fault isolation missing var = %q", got)
	}
}

func TestICUSinglePassPluralsAndPseudoLocale(t *testing.T) {
	// Single-pass safety: value of {commit} containing "{dir}" must NOT be expanded!
	got := M(EnUS, "runtime.installed", Vars{"commit": "v1-{dir}", "dir": "REAL_DIR"})
	if got != "Portable runtime installed: v1-{dir} -> REAL_DIR" {
		t.Fatalf("single-pass violated: %q", got)
	}

	// Plural rules: English 1 vs 3, Russian 1/2/5, Arabic 0/2/5/15
	if s := M(EnUS, "tray.running", Vars{"count": 1}); s != "Reims-Go — 1 VM running" {
		t.Fatalf("en plural 1 = %q", s)
	}
	if s := M(EnUS, "tray.running", Vars{"count": 3}); s != "Reims-Go — 3 VMs running" {
		t.Fatalf("en plural 3 = %q", s)
	}
	ruTmpl := "{n, plural, one {# машина} few {# машины} many {# машин} other {# машин}}"
	if s, err := FormatICU(Locale("ru-RU"), ruTmpl, Vars{"n": 2}, true); err != nil || s != "2 машины" {
		t.Fatalf("ru plural 2 = %q, err=%v", s, err)
	}
	if s, err := FormatICU(Locale("ru-RU"), ruTmpl, Vars{"n": 5}, true); err != nil || s != "5 машин" {
		t.Fatalf("ru plural 5 = %q, err=%v", s, err)
	}

	// Decimal comma formatting in German
	if s, err := FormatICU(Locale("de-DE"), "{gb, number, .1} GB", Vars{"gb": 16.5}, true); err != nil || s != "16,5 GB" {
		t.Fatalf("de-DE decimal = %q, err=%v", s, err)
	}

	// Pseudo-locale en-XA preserves {vars} and wraps in ⟦...⟧
	pseudo := M(EnXA, "vm.already_running", Vars{"name": "TahoeVM"})
	if !strings.HasPrefix(pseudo, "⟦") || !strings.HasSuffix(pseudo, "⟧") || !strings.Contains(pseudo, "TahoeVM") {
		t.Fatalf("en-XA pseudo = %q", pseudo)
	}
}

func TestGuestLocaleFromPrevLang(t *testing.T) {
	SetPluginCatalogs(nil)
	defer SetPluginCatalogs(nil)
	for raw, want := range map[string]Locale{
		"": ZhCN, "zh-Hans:0": ZhCN, "zh-Hant:0": "zh-TW", "zh-HK:0": "zh-HK",
		"zh-MO:0": "zh-HK", "zh-Hant-MO:0": "zh-HK", "zh_Hant_TW:0": "zh-TW",
		"ja:0": "ja-JP", "ko:0": "ko-KR", "tr:0": "tr-TR", "tr-TR:0": "tr-TR",
		"en:0": EnUS, "fr:0": "fr-FR", "de": "de-DE", "pt:0": "pt-BR",
		" pt_pt:12 ": "pt-PT", "EN_gb:0": "en-GB", "es-419:0": "es-419",
		"auto:0": EnUS, "ja!:0": EnUS, "tr--TR:0": EnUS, "123:0": EnUS,
	} {
		if got := GuestLocaleFromPrevLang(raw); got != want {
			t.Errorf("GuestLocaleFromPrevLang(%q) = %q, want %q", raw, got, want)
		}
	}

	SetPluginCatalogs(map[Locale]PluginCatalog{
		"pt-PT": {}, "fr-CA": {}, "fr-FR": {}, "de-CH": {}, "de-AT": {}, "es": {}, "es-ES": {},
	})
	for raw, want := range map[string]Locale{
		"pt:0": "pt-PT", "pt-BR:0": "pt-BR", "fr": "fr-FR", "de": "de-AT", "es": "es",
	} {
		if got := GuestLocaleFromPrevLang(raw); got != want {
			t.Errorf("with packs GuestLocaleFromPrevLang(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestFormatGuestTermWithLanguagePacks(t *testing.T) {
	const key = "macos.diskUtility"
	SetPluginCatalogs(map[Locale]PluginCatalog{
		"tr-TR": {Messages: map[string]string{key: "Disk İzlencesi"}},
		"ja-JP": {Messages: map[string]string{key: "ディスクユーティリティ"}},
		"zh-TW": {Messages: map[string]string{key: "磁碟工具程式"}},
		"pt-PT": {Messages: map[string]string{key: "Utilitário de Discos"}},
		"pt-AO": {Fallback: "pt-PT", Messages: map[string]string{"macos.erase": "Apagar"}},
	})
	defer SetPluginCatalogs(nil)
	for _, tc := range []struct {
		host              Locale
		guest, term, want string
	}{
		{EnUS, "tr:0", key, "Disk Utility (Disk İzlencesi)"},
		{EnUS, "tr-TR:0", key, "Disk Utility (Disk İzlencesi)"},
		{ZhCN, "ja:0", key, "「磁盘工具 (ディスクユーティリティ)」"},
		{EnUS, "zh-Hant:0", key, "Disk Utility (磁碟工具程式)"},
		{EnUS, "zh-HK:0", key, "Disk Utility (磁碟工具程式)"},
		{"ja-JP", "ja:0", key, "「ディスクユーティリティ」"},
		{EnUS, "pt-AO:0", key, "Disk Utility (Utilitário de Discos)"},
		{EnUS, "pt-AO:0", "macos.erase", "Erase (Apagar)"},
		{EnUS, "tr:0", "macos.erase", "Erase"},
		{EnUS, "zh-Hant:0", "macos.erase", "Erase (抹掉)"},
	} {
		if got := FormatGuestTerm(tc.host, tc.guest, tc.term, true); got != tc.want {
			t.Errorf("FormatGuestTerm(%q, %q, %q) = %q, want %q", tc.host, tc.guest, tc.term, got, tc.want)
		}
	}
}

func TestFormatGuestTermWithoutLanguagePacks(t *testing.T) {
	SetPluginCatalogs(nil)
	for _, guest := range []string{"en-US:0", "tr:0", "tr-TR:0", "ja-JP:0", "ko-KR:0"} {
		if got := FormatGuestTerm(EnUS, guest, "macos.diskUtility", true); got != "Disk Utility" {
			t.Errorf("en host + %s = %q", guest, got)
		}
		if got := FormatGuestTerm(ZhCN, guest, "macos.diskUtility", true); got != "「磁盘工具 (Disk Utility)」" {
			t.Errorf("zh host + %s = %q", guest, got)
		}
	}
	for _, guest := range []string{"zh-Hans:0", "zh-Hant:0", "zh-TW:0", "zh-HK:0"} {
		if got := FormatGuestTerm(ZhCN, guest, "macos.diskUtility", true); got != "「磁盘工具」" {
			t.Errorf("zh host + %s = %q", guest, got)
		}
		if got := FormatGuestTerm(EnUS, guest, "macos.diskUtility", true); got != "Disk Utility (磁盘工具)" {
			t.Errorf("en host + %s = %q", guest, got)
		}
	}
}

func TestCodedErrorSupportability(t *testing.T) {
	ce := NewCodedError(ZhCN, "E_VM_CLONE_RUNNING", "err.clone.source_running", Vars{"name": "macOS-15"}, io.ErrUnexpectedEOF)
	if !errors.Is(ce, io.ErrUnexpectedEOF) {
		t.Fatal("Unwrap failed")
	}
	wire := ce.Error()
	if !strings.Contains(wire, "[E_VM_CLONE_RUNNING]") || !strings.Contains(wire, "macOS-15") || !strings.Contains(wire, "[detail] unexpected EOF") {
		t.Fatalf("unexpected wire format: %q", wire)
	}
	cliEn := FormatCLIError(EnUS, ce)
	if !strings.HasPrefix(cliEn, "[E_VM_CLONE_RUNNING] Stop “macOS-15”") {
		t.Fatalf("FormatCLIError(EnUS) = %q", cliEn)
	}
}

func TestSecurityAndAuditRegressions(t *testing.T) {
	defer SetPluginCatalogs(nil)

	// H-1: Malicious printf width specifiers must never trigger multi-hundred-MB Sprintf allocations,
	// literal '%' must survive intact, and legacy v1 %s/%d positional templates rewrite cleanly.
	SetPluginCatalogs(map[Locale]PluginCatalog{
		Locale("de-DE"): {
			Fallback: EnUS,
			Messages: map[string]string{
				"test.width_dos":  "%999999999s",
				"test.literal":    "100% offline",
				"test.positional": "%s -> %d",
			},
		},
	})
	if got := T(Locale("de-DE"), "test.width_dos", "x"); got != "%999999999s" {
		t.Fatalf("expected unexpanded width specifier, got len=%d (%q)", len(got), got[:min(len(got), 32)])
	}
	if got := T(Locale("de-DE"), "test.literal", "unused"); got != "100% offline" {
		t.Fatalf("literal percent corrupted: %q", got)
	}
	if got := T(Locale("de-DE"), "test.positional", "disk0", 42); got != "disk0 -> 42" {
		t.Fatalf("legacy positional rewrite failed: %q", got)
	}

	// M-7: EffectiveLocale must fall back when a configured locale pack is absent/disabled,
	// and activate once registered.
	if got := EffectiveLocale("de-DE"); got != Locale("de-DE") {
		t.Fatalf("EffectiveLocale(active de-DE) = %q, want de-DE", got)
	}
	SetPluginCatalogs(nil)
	if got := EffectiveLocale("ja-JP"); got != EnUS {
		t.Fatalf("EffectiveLocale(inactive ja-JP) = %q, want en-US", got)
	}
	if got := EffectiveLocale("zh-HK"); got != ZhCN {
		t.Fatalf("EffectiveLocale(inactive zh-HK) = %q, want zh-CN", got)
	}

	// H-2: CodedError must redact SMC OSK, serials, MAC addresses, Bearer tokens, and cap length.
	leakyErr := errors.New(`qemu args: osk=SYNTHETIC_OSK_FIXTURE_DO_NOT_USE --applesmc-osk SYNTHETIC_FYRUN_OSK_DO_NOT_USE serial=FAKE0000TEST mac=02:00:00:00:00:01 Authorization: Bearer secret_jwt_token_123456 "token":"tok_secret_987654321"`)
	ce := NewCodedError(EnUS, "E_QEMU_ARGS", "err.clone.source_running", Vars{"name": "Tahoe"}, leakyErr)
	for _, surface := range []string{ce.Error(), FormatCLIError(EnUS, ce)} {
		for _, forbidden := range []string{
			"SYNTHETIC_OSK_FIXTURE",
			"SYNTHETIC_FYRUN_OSK",
			"FAKE0000TEST",
			"02:00:00:00:00:01",
			"secret_jwt_token_123456",
			"tok_secret_987654321",
		} {
			if strings.Contains(surface, forbidden) {
				t.Fatalf("secret %q leaked in surface %q", forbidden, surface)
			}
		}
	}
	hugeDetail := ce.WithDetail(strings.Repeat("x", 16384))
	if len(hugeDetail.RawDetail) > 9000 {
		t.Fatalf("expected detail cap <= 9KB, got %d bytes", len(hugeDetail.RawDetail))
	}

	// M-6 & L-3: ICU plural/number safety on NaN/Inf/huge floats + bounded AST cache eviction.
	for _, extreme := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 1e25} {
		cat := SelectPluralCategory(Locale("ru-RU"), extreme)
		if cat != "other" {
			t.Fatalf("SelectPluralCategory(ru-RU, %v) = %q, want other", extreme, cat)
		}
	}
	for i := 0; i < 2300; i++ {
		tmpl := fmt.Sprintf("item-%d: {n, plural, one {# file} other {# files}}", i)
		out, err := FormatICU(EnUS, tmpl, Vars{"n": 2}, true)
		if err != nil || !strings.HasSuffix(out, "2 files") {
			t.Fatalf("icuCache iteration %d failed: out=%q err=%v", i, out, err)
		}
	}

	// L-2: Unified 8-subtag RTL detection.
	for _, rtl := range []Locale{"ar-SA", "he-IL", "iw-IL", "fa-IR", "ur-PK", "ps-AF", "dv-MV", "yi"} {
		if !IsRTLLocale(rtl) || DirOf(rtl) != "rtl" {
			t.Fatalf("expected RTL for %q", rtl)
		}
	}
	if IsRTLLocale("ja-JP") || DirOf(EnUS) != "ltr" {
		t.Fatal("unexpected RTL for LTR locale")
	}
}

func TestPR10ReviewHardeningRegressions(t *testing.T) {
	defer SetPluginCatalogs(nil)

	// 1. Quoted OSK with spaces must be redacted, while benign "serial connection refused" stays intact.
	quotedLeak := errors.New(`-device isa-applesmc,osk="synthetic osk with spaces 123456" serial connection refused serial=FAKE0000TEST mac_address=AA-BB-CC-DD-EE-FF`)
	ce := NewCodedError(EnUS, "E_TEST", "err.clone.source_running", Vars{"name": "VM"}, quotedLeak)
	if strings.Contains(ce.RawDetail, "synthetic osk") {
		t.Fatalf("quoted OSK leaked: %q", ce.RawDetail)
	}
	if !strings.Contains(ce.RawDetail, "serial connection refused") {
		t.Fatalf("benign English text was corrupted: %q", ce.RawDetail)
	}
	if strings.Contains(ce.RawDetail, "FAKE0000TEST") || strings.Contains(ce.RawDetail, "AA-BB-CC-DD-EE-FF") {
		t.Fatalf("serial or hyphenated MAC leaked: %q", ce.RawDetail)
	}
	serialIs := NewCodedError(EnUS, "E_TEST", "err.clone.source_running", Vars{"name": "VM"}, errors.New("OpenCore presents the VM as an iMac20,1; its serial is C02FDGY9PN5T"))
	if strings.Contains(serialIs.RawDetail, "C02FDGY9PN5T") || !strings.Contains(serialIs.RawDetail, "its serial is [redacted]") {
		t.Fatalf("serial after \"is\" leaked: %q", serialIs.RawDetail)
	}

	// 2. UTF-8-safe truncation of multi-byte CJK raw details.
	cjkDetail := ce.WithDetail(strings.Repeat("汉", 4000))
	if !utf8.ValidString(cjkDetail.RawDetail) {
		t.Fatalf("truncated CJK RawDetail is not valid UTF-8")
	}

	// 3. ICU nesting depth and template length caps reject abusive templates.
	deep := strings.Repeat("{a, select, other {", 20) + "x" + strings.Repeat("}}", 20)
	if _, _, err := ParseICU(deep); err == nil {
		t.Fatal("expected deep ICU template to fail depth limit")
	}
	if _, _, err := ParseICU(strings.Repeat("a", maxICUTemplateLen+1)); err == nil {
		t.Fatal("expected oversized ICU template to fail length limit")
	}

	// 4. FallbackChain always retains built-in anchors even under deep plugin fallback chains.
	SetPluginCatalogs(map[Locale]PluginCatalog{
		Locale("aa-Latn-US-x-a"): {Fallback: Locale("bb-BB")},
		Locale("bb-BB"):          {Fallback: Locale("cc-CC")},
		Locale("cc-CC"):          {Fallback: Locale("dd-DD")},
		Locale("dd-DD"):          {Fallback: Locale("ee-EE")},
	})
	chain := FallbackChain(Locale("aa-Latn-US-x-a"))
	hasEn, hasZh := false, false
	for _, c := range chain {
		if c == EnUS {
			hasEn = true
		}
		if c == ZhCN {
			hasZh = true
		}
	}
	if !hasEn || !hasZh {
		t.Fatalf("FallbackChain dropped built-in anchors: %v", chain)
	}

	// 5. DetectOSLocaleTag maps C.UTF-8 to en-US (not zh-CN).
	t.Setenv("REIMS_GO_LANG", "")
	t.Setenv("LC_ALL", "C.UTF-8")
	if got := DetectOSLocaleTag(); got != EnUS {
		t.Fatalf("DetectOSLocaleTag(C.UTF-8) = %q, want en-US", got)
	}

	// 6. Zero-var plugin message containing bogus {unknownVar} isolates fault and falls back.
	SetPluginCatalogs(map[Locale]PluginCatalog{
		Locale("ja-JP"): {
			Fallback: EnUS,
			Messages: map[string]string{
				"tray.quit": "Quit {unknownVar}",
			},
		},
	})
	if got := M(Locale("ja-JP"), "tray.quit", nil); strings.Contains(got, "{unknownVar}") {
		t.Fatalf("zero-var plugin message bypassed fault isolation: %q", got)
	}

	// 7. PseudoLocalize round-trips quoted literal braces cleanly through FormatICU.
	pseudo := PseudoLocalize("Show '{literal}' for {name}")
	if formatted, err := FormatICU(EnUS, pseudo, Vars{"name": "Tahoe"}, false); err != nil || !strings.Contains(formatted, "Tahoe") || !strings.Contains(formatted, "{") {
		t.Fatalf("PseudoLocalize round-trip failed: pseudo=%q formatted=%q err=%v", pseudo, formatted, err)
	}
}
