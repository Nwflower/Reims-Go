package market

import (
	"context"
	"strings"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// MarketEntryLocales returns the canonical UI language tags a locale pack
// provides. An explicit Locales list is authoritative; otherwise the tags and
// the languages its name is translated into stand in for it (an index entry
// translates its own name into the language it ships).
func MarketEntryLocales(e MarketEntry) []string {
	var raw []string
	if len(e.Locales) > 0 {
		raw = e.Locales
	} else {
		raw = append(raw, e.Tags...)
		for k := range e.Name.Extra {
			raw = append(raw, k)
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, r := range raw {
		canon, ok := i18n.ParseLocale(r)
		if !ok || seen[string(canon)] {
			continue
		}
		seen[string(canon)] = true
		out = append(out, string(canon))
	}
	return out
}

// localeMatch scores how well a pack providing have serves want: 2 for the
// same tag, 1 for the same language (except Chinese, where the script
// differs between regions), 0 for no match.
func localeMatch(have, want string) int {
	if strings.EqualFold(have, want) {
		return 2
	}
	hl, wl := primaryLanguage(have), primaryLanguage(want)
	if hl == wl && wl != "zh" {
		return 1
	}
	return 0
}

func primaryLanguage(tag string) string {
	tag = strings.ToLower(tag)
	if i := strings.IndexByte(tag, '-'); i >= 0 {
		return tag[:i]
	}
	return tag
}

// SuggestLocalePack finds the market language pack that best serves tag:
// installable (compatible, not withdrawn, not installed), exact language
// first, then the most trusted. It returns nil when there is none or the
// market is unreachable.
func (c *MarketClient) SuggestLocalePack(ctx context.Context, installed []plugin.PluginInfo, tag string) *MarketCatalogItem {
	want, ok := i18n.ParseLocale(tag)
	if !ok {
		return nil
	}
	res := c.Browse(ctx, installed, MarketBrowseOptions{Kind: "locale"})
	var best *MarketCatalogItem
	bestScore := 0
	// Items arrive most-trusted first, so a tie keeps the earlier one.
	for i := range res.Items {
		it := res.Items[i]
		if it.Installed || it.Withdrawn != nil || !it.Compatible {
			continue
		}
		score := 0
		for _, have := range MarketEntryLocales(it.Entry) {
			if s := localeMatch(have, string(want)); s > score {
				score = s
			}
		}
		if score > bestScore {
			cp := it
			best, bestScore = &cp, score
		}
	}
	return best
}
