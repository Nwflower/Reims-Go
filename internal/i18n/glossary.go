package i18n

import "strings"

// Built-in Apple official macOS UI terminology for guest languages beyond the
// two built-in host locales, so FormatGuestTerm works out-of-the-box whenever
// a user installs a Traditional Chinese, Japanese, Korean, or Turkish macOS
// guest even without installing a host language pack first.
var builtinMacOSGlossaryExtra = map[Locale]map[string]string{
	Locale("zh-TW"): {
		"macos.recovery":              "復原",
		"macos.utilitiesTerminal":     "工具程式 › 終端機",
		"macos.appsUtilitiesTerminal": "應用程式 › 工具程式 › 終端機",
		"macos.reinstallMacOS":        "重新安裝 macOS",
		"macos.diskUtility":           "磁碟工具程式",
		"macos.showAllDevices":        "檢視 › 顯示所有裝置",
		"macos.erase":                 "清除",
		"macos.volume":                "卷宗",
		"macos.guidPartitionMap":      "GUID 分割區配置表",
		"macos.setupAssistant":        "設定輔助程式",
		"macos.otherSignInSetUpLater": "其他登入選項 › 稍後設定",
		"macos.finder":                "Finder",
	},
	Locale("zh-HK"): {
		"macos.recovery":              "復原",
		"macos.utilitiesTerminal":     "工具程式 › 終端機",
		"macos.appsUtilitiesTerminal": "應用程式 › 工具程式 › 終端機",
		"macos.reinstallMacOS":        "重新安裝 macOS",
		"macos.diskUtility":           "磁碟工具程式",
		"macos.showAllDevices":        "檢視 › 顯示所有裝置",
		"macos.erase":                 "清除",
		"macos.volume":                "卷宗",
		"macos.guidPartitionMap":      "GUID 分割區配置表",
		"macos.setupAssistant":        "設定輔助程式",
		"macos.otherSignInSetUpLater": "其他登入選項 › 稍後設定",
		"macos.finder":                "Finder",
	},
	Locale("ja-JP"): {
		"macos.recovery":              "復旧",
		"macos.utilitiesTerminal":     "ユーティリティ › ターミナル",
		"macos.appsUtilitiesTerminal": "アプリケーション › ユーティリティ › ターミナル",
		"macos.reinstallMacOS":        "macOSを再インストール",
		"macos.diskUtility":           "ディスクユーティリティ",
		"macos.showAllDevices":        "表示 › すべてのデバイスを表示",
		"macos.erase":                 "消去",
		"macos.volume":                "ボリューム",
		"macos.guidPartitionMap":      "GUIDパーティションマップ",
		"macos.setupAssistant":        "設定アシスタント",
		"macos.otherSignInSetUpLater": "その他のサインインオプション › あとで設定",
		"macos.finder":                "Finder",
	},
	Locale("ko-KR"): {
		"macos.recovery":              "복구",
		"macos.utilitiesTerminal":     "유틸리티 › 터미널",
		"macos.appsUtilitiesTerminal": "응용 프로그램 › 유틸리티 › 터미널",
		"macos.reinstallMacOS":        "macOS 재설치",
		"macos.diskUtility":           "디스크 유틸리티",
		"macos.showAllDevices":        "보기 › 모든 기기 보기",
		"macos.erase":                 "지우기",
		"macos.volume":                "볼륨",
		"macos.guidPartitionMap":      "GUID 파티션 맵",
		"macos.setupAssistant":        "설정 지원",
		"macos.otherSignInSetUpLater": "기타 로그인 옵션 › 나중에 설정",
		"macos.finder":                "Finder",
	},
	Locale("tr-TR"): {
		"macos.recovery":              "Kurtarma",
		"macos.utilitiesTerminal":     "İzlenceler › Terminal",
		"macos.appsUtilitiesTerminal": "Uygulamalar › İzlenceler › Terminal",
		"macos.reinstallMacOS":        "Yeniden Yükle: macOS",
		"macos.diskUtility":           "Disk İzlencesi",
		"macos.showAllDevices":        "Görüntü › Tüm Aygıtları Göster",
		"macos.erase":                 "Sil",
		"macos.volume":                "Disk Bölümü",
		"macos.guidPartitionMap":      "GUID Bölüntü Haritası",
		"macos.setupAssistant":        "Ayarlama Yardımcısı",
		"macos.finder":                "Finder",
	},
}

// GuestLocaleFromPrevLang converts an OpenCore NVRAM prev-lang:kbd string
// (e.g. "zh-Hans:0", "zh-Hant:0", "en-US:0", "ja-JP:0") into a canonical Locale.
func GuestLocaleFromPrevLang(prevLang string) Locale {
	raw := strings.TrimSpace(prevLang)
	if idx := strings.IndexByte(raw, ':'); idx >= 0 {
		raw = raw[:idx]
	}
	low := strings.ToLower(raw)
	switch {
	case low == "" || low == "zh-hans" || low == "zh-cn":
		return ZhCN
	case low == "zh-hant" || low == "zh-tw":
		return Locale("zh-TW")
	case low == "zh-hk" || low == "zh-mo":
		return Locale("zh-HK")
	case strings.HasPrefix(low, "ja"):
		return Locale("ja-JP")
	case strings.HasPrefix(low, "ko"):
		return Locale("ko-KR")
	case low == "tr" || strings.HasPrefix(low, "tr-"):
		return Locale("tr-TR")
	case strings.HasPrefix(low, "en"):
		return EnUS
	default:
		if parsed, ok := ParseLocale(raw); ok {
			return parsed
		}
		return EnUS
	}
}

func lookupGlossaryTerm(loc Locale, key string) string {
	ensureCatalog()
	canon := ResolveLocale(string(loc))
	for _, step := range FallbackChain(canon) {
		if step == EnXA {
			return PseudoLocalize(lookupGlossaryTerm(EnUS, key))
		}
		pluginCatalogMu.RLock()
		pack, hasPack := pluginCatalogs[step]
		pluginCatalogMu.RUnlock()
		if hasPack && pack.Messages != nil {
			if v, ok := pack.Messages[key]; ok && v != "" {
				return v
			}
		}
		if extra, ok := builtinMacOSGlossaryExtra[step]; ok {
			if v, ok := extra[key]; ok && v != "" {
				return v
			}
		}
		if base, ok := catalog[step]; ok {
			if v, ok := base[key]; ok && v != "" {
				return v
			}
		}
	}
	return key
}

// IsCJKLocale reports whether loc uses Chinese, Japanese, or Korean typography
// conventions (such as corner brackets 「...」 around UI target labels).
func IsCJKLocale(loc Locale) bool {
	switch primarySubtag(string(ResolveLocale(string(loc)))) {
	case "zh", "ja", "ko":
		return true
	default:
		return false
	}
}

// FormatGuestTerm resolves an Apple macOS UI term (e.g. "macos.diskUtility")
// in the host's UI language and, whenever the guest VM's configured macOS
// language differs, appends the exact Apple UI label shown inside the guest
// (e.g. 「磁盘工具 (Disk Utility)」 or "Disk Utility (磁盘工具)").
func FormatGuestTerm(hostLoc Locale, guestPrevLang, key string, bracketed bool) string {
	resolvedHost := ResolveLocale(string(hostLoc))
	hostTerm := lookupGlossaryTerm(resolvedHost, key)

	var combined string
	if strings.TrimSpace(guestPrevLang) != "" {
		guestLoc := GuestLocaleFromPrevLang(guestPrevLang)
		// For pseudo-locale en-XA, compare base English term unless guest is non-English.
		guestTerm := lookupGlossaryTerm(guestLoc, key)
		baseHostTerm := hostTerm
		if resolvedHost == EnXA {
			baseHostTerm = lookupGlossaryTerm(EnUS, key)
		}
		if guestTerm != "" && !strings.EqualFold(baseHostTerm, guestTerm) {
			combined = hostTerm + " (" + guestTerm + ")"
		}
	}
	if combined == "" {
		combined = hostTerm
	}
	if bracketed && IsCJKLocale(resolvedHost) {
		return "「" + combined + "」"
	}
	return combined
}
