package market_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/market"
)

// Entries shaped like the live index: no explicit locales, the language shows
// up in tags and in the name's translations.
const localeIndexJSON = `{
  "schema": 1,
  "plugins": [
    {"id": "official.lang.zh-tw", "version": "1.0.0", "kind": "locale", "trust": "official", "channel": "stable",
     "name": {"zh-CN": "繁体中文语言包", "en-US": "Traditional Chinese", "zh-TW": "繁體中文語言套件", "zh-HK": "繁體中文語言套件"},
     "tags": ["locale", "i18n", "zh-TW", "traditional-chinese", "繁體中文"],
     "download_url": "https://example.invalid/a.zip", "sha256": "SUM"},
    {"id": "community.lang.ko-kr", "version": "1.0.0", "kind": "locale", "trust": "community", "channel": "stable",
     "name": {"zh-CN": "韩语语言包", "en-US": "Korean", "ko-KR": "한국어 언어팩"},
     "tags": ["locale", "ko-KR"],
     "download_url": "https://example.invalid/b.zip", "sha256": "SUM"},
    {"id": "community.lang.ja-jp-old", "version": "1.0.0", "kind": "locale", "trust": "community", "channel": "stable",
     "name": {"en-US": "Japanese"}, "locales": ["ja-JP"],
     "engines": {"pluginApi": "^99.0.0"},
     "download_url": "https://example.invalid/c.zip", "sha256": "SUM"},
    {"id": "community.theme.ko", "version": "1.0.0", "kind": "theme", "trust": "community", "channel": "stable",
     "name": {"en-US": "Seoul Theme", "ko-KR": "서울 테마"},
     "download_url": "https://example.invalid/d.zip", "sha256": "SUM"}
  ]
}`

func TestMarketEntryLocales(t *testing.T) {
	var idx market.MarketIndex
	if err := json.Unmarshal([]byte(strings.ReplaceAll(localeIndexJSON, "SUM", strings.Repeat("a", 64))), &idx); err != nil {
		t.Fatal(err)
	}
	got := market.MarketEntryLocales(idx.Plugins[0])
	sort.Strings(got)
	// Non-language tags such as "locale" and "i18n" are dropped.
	want := []string{"zh-HK", "zh-TW"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("zh-TW pack locales = %v, want %v", got, want)
	}
	if got := market.MarketEntryLocales(idx.Plugins[2]); !reflect.DeepEqual(got, []string{"ja-JP"}) {
		t.Fatalf("explicit locales = %v, want [ja-JP]", got)
	}
}

func TestSuggestLocalePack(t *testing.T) {
	body := strings.ReplaceAll(localeIndexJSON, "SUM", strings.Repeat("a", 64))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	mc := market.NewMarketClient(market.MarketClientOptions{
		Layout: plugin.PluginsLayout{}, HostVersion: "0.2.10",
		URLs: []string{srv.URL + "/index.json"}, CacheTTL: time.Minute, AllowInsecureLocalhost: true,
	})
	suggest := func(tag string, installed ...plugin.PluginInfo) string {
		if it := mc.SuggestLocalePack(context.Background(), installed, tag); it != nil {
			return it.Entry.ID
		}
		return ""
	}

	cases := map[string]string{
		"zh-TW": "official.lang.zh-tw",
		"zh-HK": "official.lang.zh-tw",  // listed among the pack's name translations
		"ko-KR": "community.lang.ko-kr", // the Korean theme is not a language pack
		"ko":    "community.lang.ko-kr", // same language, no region
		"zh-MO": "",                     // Chinese never matches across regions
		"ja-JP": "",                     // only candidate is incompatible
		"de-DE": "",
	}
	for tag, want := range cases {
		if got := suggest(tag); got != want {
			t.Errorf("SuggestLocalePack(%q) = %q, want %q", tag, got, want)
		}
	}
	if got := suggest("zh-TW", plugin.PluginInfo{ID: "official.lang.zh-tw", Version: "1.0.0"}); got != "" {
		t.Errorf("already-installed pack suggested again: %q", got)
	}
}
