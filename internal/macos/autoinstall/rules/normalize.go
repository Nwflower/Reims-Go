package rules

import (
	"image"
	"strings"
	"unicode"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/ocr"
)

func isCJK(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r)
}

// NormalizeText removes spaces inserted between CJK runes by Windows.Media.Ocr
// (e.g. "实 用 工 具" -> "实用工具"), folds full-width forms to ASCII, lowercases,
// and trims punctuation and ellipses.
func NormalizeText(s string) string {
	var runes []rune
	for _, r := range s {
		if r >= 0xFF01 && r <= 0xFF5E {
			r = r - 0xFF01 + 0x21
		} else if r == 0x3000 {
			r = ' '
		}
		if r == '…' {
			continue
		}
		r = unicode.ToLower(r)
		runes = append(runes, r)
	}
	var out []rune
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if unicode.IsSpace(r) {
			if len(out) == 0 {
				continue
			}
			prev := out[len(out)-1]
			// Look ahead to next non-space rune.
			j := i + 1
			for j < len(runes) && unicode.IsSpace(runes[j]) {
				j++
			}
			if j >= len(runes) {
				break
			}
			next := runes[j]
			i = j - 1
			// Drop spaces adjacent to CJK characters to reverse WinRT spacing.
			if isCJK(prev) || isCJK(next) {
				continue
			}
			out = append(out, ' ')
			continue
		}
		out = append(out, r)
	}
	trimmed := strings.TrimSpace(string(out))
	trimmed = strings.Trim(trimmed, ".,:;!?()[]{}\"'`~-—–•·")
	return trimmed
}

// CompactText removes all spaces after NormalizeText for tolerant phrase matching.
func CompactText(s string) string {
	return strings.ReplaceAll(NormalizeText(s), " ", "")
}

// MatchPhrase matches needle against haystack using priority:
//  1. exact normalized match
//  2. unnegated substring match (normalized or space-compacted)
//  3. optional Levenshtein distance <= 1 for normalized needles >= 4 runes
//     (avoiding high-risk negation inversions such as "use" vs "don't use",
//     "agree" vs "disagree", or "同意" vs "不同意")
func MatchPhrase(haystack, needle string, fuzzy bool) bool {
	hn := NormalizeText(haystack)
	nn := NormalizeText(needle)
	if nn == "" || hn == "" {
		return false
	}
	hc := CompactText(haystack)
	nc := CompactText(needle)
	needleNeg := startsWithNegation(nc)

	if hn == nn {
		return true
	}
	if hasUnnegatedMatch(hn, nn, needleNeg) {
		return true
	}
	if nc != "" && hasUnnegatedMatch(hc, nc, needleNeg) {
		return true
	}
	// If every exact occurrence of needle in haystack was negated (e.g. "不使用" vs "使用"),
	// do not let fuzzy matching bypass the negation guard.
	if !needleNeg && nc != "" && strings.Contains(hc, nc) {
		return false
	}
	if !fuzzy {
		return false
	}
	nr := []rune(nc)
	minFuzzy := 4
	if isPureASCIIWord(nc) {
		// Short pure-ASCII needles (e.g. "siri", "skip", "agree") collide easily
		// with unrelated 3-5 char sliding substrings at Levenshtein <= 1.
		minFuzzy = 6
	}
	if len(nr) < minFuzzy {
		return false
	}
	hr := []rune(hc)
	if len(hr) < len(nr)-1 {
		return false
	}
	for start := 0; start < len(hr); start++ {
		if !needleNeg && isPrecededByNegation(string(hr[:start])) {
			continue
		}
		for _, span := range []int{len(nr) - 1, len(nr), len(nr) + 1} {
			if span <= 0 || start+span > len(hr) {
				continue
			}
			cand := hr[start : start+span]
			if !needleNeg && startsWithNegation(string(cand)) {
				continue
			}
			if levenshtein(cand, nr) <= 1 {
				return true
			}
		}
	}
	return false
}

var (
	cjkNegPrefixes   = []string{"不", "未", "非", "别"}
	latinNegPrefixes = []string{"don't", "dont", "not", "no", "dis"}
)

func startsWithNegation(compact string) bool {
	for _, p := range cjkNegPrefixes {
		if strings.HasPrefix(compact, p) {
			return true
		}
	}
	for _, p := range latinNegPrefixes {
		if strings.HasPrefix(compact, p) {
			return true
		}
	}
	return false
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// isPrecededByNegation reports whether prefix immediately ends with a negation
// token that would invert a following positive phrase.
func isPrecededByNegation(prefix string) bool {
	trimmed := strings.TrimRight(prefix, " ")
	if trimmed == "" {
		return false
	}
	for _, p := range cjkNegPrefixes {
		if strings.HasSuffix(trimmed, p) {
			return true
		}
	}
	for _, p := range latinNegPrefixes {
		if !strings.HasSuffix(trimmed, p) {
			continue
		}
		// Require a word boundary before Latin negation prefixes when spaces are
		// present (or start of string) so words like "marino" do not look like "no".
		before := len(trimmed) - len(p)
		if before == 0 || !isASCIILetter(trimmed[before-1]) {
			return true
		}
		// Also catch joined compact Latin forms like "cannot" + "agree" or "didn't" + "use".
		if p == "not" && strings.HasSuffix(trimmed, "cannot") {
			return true
		}
	}
	return false
}

func hasUnnegatedMatch(haystack, needle string, needleNeg bool) bool {
	if needle == "" {
		return false
	}
	offset := 0
	for {
		idx := strings.Index(haystack[offset:], needle)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		if needleNeg || !isPrecededByNegation(haystack[:pos]) {
			// For pure Latin needles in spaced text, reject mid-word suffixes like
			// "disagree" matching "agree" even if preceded by another prefix.
			if isASCIILetter(needle[0]) && pos > 0 && isASCIILetter(haystack[pos-1]) && strings.Contains(haystack, " ") {
				offset = pos + 1
				continue
			}
			return true
		}
		offset = pos + 1
	}
}

func levenshtein(a, b []rune) int {
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 0
			if a[i-1] != b[j-1] {
				cost = 1
			}
			m := prev[j] + 1
			if cur[j-1]+1 < m {
				m = cur[j-1] + 1
			}
			if prev[j-1]+cost < m {
				m = prev[j-1] + cost
			}
			cur[j] = m
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

type scoredHit struct {
	line      ocr.Line
	pt        image.Point
	tier      int // 0 = exact whole line, 1 = short button/action line, 2 = sentence/prose line
	wordCount int
	extraLen  int
	centerY   int
}

func betterScoredHit(a, b scoredHit) bool {
	if a.tier != b.tier {
		return a.tier < b.tier
	}
	if a.wordCount != b.wordCount {
		return a.wordCount < b.wordCount
	}
	if a.extraLen != b.extraLen {
		return a.extraLen < b.extraLen
	}
	// Dialog buttons sit below explanatory body prose inside modal/body ROIs.
	return a.centerY > b.centerY
}

// FindHit locates the best matching word or line rectangle among OCR lines for
// any candidate phrase and returns its clickable center point.
func FindHit(lines []ocr.Line, candidates []string, fuzzy bool) (ocr.Line, image.Point, bool) {
	// Pass 0: exact whole-line normalized match (isolated buttons such as "Skip",
	// "Don't Use", "Set Up Later", "跳过" beat any occurrence inside body prose).
	for _, cand := range candidates {
		wantNorm := NormalizeText(cand)
		if wantNorm == "" {
			continue
		}
		var (
			best  scoredHit
			found bool
		)
		for _, ln := range lines {
			if ln.Rect.Empty() || NormalizeText(ln.Text) != wantNorm {
				continue
			}
			pt := rectCenter(ln.Rect)
			h := scoredHit{line: ln, pt: pt, tier: 0, wordCount: len(ln.Words), centerY: pt.Y}
			if !found || betterScoredHit(h, best) {
				best = h
				found = true
			}
		}
		if found {
			return best.line, best.pt, true
		}
	}
	// Pass 1a: exact normalized word-level match (highest precision on dense bars
	// such as menu_bar or "Disagree / Agree" action bars). Prefer short button
	// rows over words embedded in multi-word prose sentences.
	for _, cand := range candidates {
		wantNorm := NormalizeText(cand)
		if wantNorm == "" {
			continue
		}
		needleNeg := startsWithNegation(CompactText(cand))
		var (
			best  scoredHit
			found bool
		)
		for _, ln := range lines {
			lineWordCount := len(ln.Words)
			tier := 2
			if NormalizeText(ln.Text) == wantNorm {
				tier = 0
			} else if lineWordCount <= 3 {
				tier = 1
			}
			for idx, w := range ln.Words {
				if w.Rect.Empty() {
					continue
				}
				if NormalizeText(w.Text) == wantNorm {
					if !needleNeg && idx > 0 && isPrecededByNegation(CompactText(ln.Words[idx-1].Text)) {
						continue
					}
					pt := rectCenter(w.Rect)
					h := scoredHit{
						line:      ocr.Line{Text: w.Text, Rect: w.Rect},
						pt:        pt,
						tier:      tier,
						wordCount: lineWordCount,
						extraLen:  len([]rune(CompactText(ln.Text))) - len([]rune(CompactText(cand))),
						centerY:   pt.Y,
					}
					if h.extraLen < 0 {
						h.extraLen = 0
					}
					if !found || betterScoredHit(h, best) {
						best = h
						found = true
					}
				}
			}
		}
		if found {
			return best.line, best.pt, true
		}
	}
	// Pass 1b: unnegated substring word-level match (preferring short/lower rows).
	for _, cand := range candidates {
		wantCompact := CompactText(cand)
		needleNeg := startsWithNegation(wantCompact)
		var (
			best  scoredHit
			found bool
		)
		for _, ln := range lines {
			lineWordCount := len(ln.Words)
			tier := 2
			if lineWordCount <= 3 {
				tier = 1
			}
			for idx, w := range ln.Words {
				if MatchPhrase(w.Text, cand, false) && !w.Rect.Empty() {
					if !needleNeg && idx > 0 && isPrecededByNegation(CompactText(ln.Words[idx-1].Text)) {
						continue
					}
					pt := rectCenter(w.Rect)
					extra := len([]rune(CompactText(ln.Text))) - len([]rune(wantCompact))
					if extra < 0 {
						extra = 0
					}
					h := scoredHit{
						line:      ocr.Line{Text: w.Text, Rect: w.Rect},
						pt:        pt,
						tier:      tier,
						wordCount: lineWordCount,
						extraLen:  extra,
						centerY:   pt.Y,
					}
					if !found || betterScoredHit(h, best) {
						best = h
						found = true
					}
				}
			}
		}
		if found {
			return best.line, best.pt, true
		}
	}
	// Pass 2: exact/substring line-level match (multi-word phrases like "Set Up Later" or "实用工具"),
	// ranking standalone/short button lines ahead of long explanatory sentences.
	for _, cand := range candidates {
		wantNorm := NormalizeText(cand)
		wantCompact := CompactText(cand)
		var (
			best  scoredHit
			found bool
		)
		for _, ln := range lines {
			if !MatchPhrase(ln.Text, cand, false) || ln.Rect.Empty() {
				continue
			}
			r := ln.Rect
			if subR, ok := locatePhraseSubRect(ln, cand, false); ok {
				r = subR
			}
			pt := rectCenter(r)
			extra := len([]rune(CompactText(ln.Text))) - len([]rune(wantCompact))
			if extra < 0 {
				extra = 0
			}
			tier := 2
			if NormalizeText(ln.Text) == wantNorm {
				tier = 0
			} else if extra <= 6 && len(ln.Words) <= 4 {
				tier = 1
			}
			h := scoredHit{
				line:      ocr.Line{Text: ln.Text, Rect: r},
				pt:        pt,
				tier:      tier,
				wordCount: len(ln.Words),
				extraLen:  extra,
				centerY:   pt.Y,
			}
			if !found || betterScoredHit(h, best) {
				best = h
				found = true
			}
		}
		if found {
			return best.line, best.pt, true
		}
	}
	if !fuzzy {
		return ocr.Line{}, image.Point{}, false
	}
	// Pass 3: fuzzy word/line match.
	for _, cand := range candidates {
		wantCompact := CompactText(cand)
		var (
			best  scoredHit
			found bool
		)
		for _, ln := range lines {
			if !MatchPhrase(ln.Text, cand, true) || ln.Rect.Empty() {
				continue
			}
			r := ln.Rect
			if subR, ok := locatePhraseSubRect(ln, cand, true); ok {
				r = subR
			}
			pt := rectCenter(r)
			extra := len([]rune(CompactText(ln.Text))) - len([]rune(wantCompact))
			if extra < 0 {
				extra = 0
			}
			tier := 2
			if extra <= 4 && len(ln.Words) <= 4 {
				tier = 1
			}
			h := scoredHit{
				line:      ocr.Line{Text: ln.Text, Rect: r},
				pt:        pt,
				tier:      tier,
				wordCount: len(ln.Words),
				extraLen:  extra,
				centerY:   pt.Y,
			}
			if !found || betterScoredHit(h, best) {
				best = h
				found = true
			}
		}
		if found {
			return best.line, best.pt, true
		}
	}
	return ocr.Line{}, image.Point{}, false
}

func locatePhraseSubRect(ln ocr.Line, cand string, fuzzy bool) (image.Rectangle, bool) {
	if len(ln.Words) == 0 {
		return image.Rectangle{}, false
	}
	wantCompact := CompactText(cand)
	needleNeg := startsWithNegation(wantCompact)
	var (
		bestRect  image.Rectangle
		found     bool
		bestExact bool
		bestExtra int
		bestSpan  int
		bestWidth int
	)
	for i := 0; i < len(ln.Words); i++ {
		if !needleNeg && i > 0 && isPrecededByNegation(CompactText(ln.Words[i-1].Text)) {
			continue
		}
		var joined strings.Builder
		var rect image.Rectangle
		for j := i; j < len(ln.Words) && j < i+10; j++ {
			if j > i {
				joined.WriteByte(' ')
			}
			joined.WriteString(ln.Words[j].Text)
			if rect.Empty() {
				rect = ln.Words[j].Rect
			} else {
				rect = rect.Union(ln.Words[j].Rect)
			}
			txt := joined.String()
			if !MatchPhrase(txt, cand, fuzzy) {
				continue
			}
			gotCompact := CompactText(txt)
			exact := wantCompact != "" && gotCompact == wantCompact
			extra := len([]rune(gotCompact)) - len([]rune(wantCompact))
			if extra < 0 {
				extra = -extra
			}
			span := j - i + 1
			width := rect.Dx()
			better := !found ||
				(exact && !bestExact) ||
				(exact == bestExact && extra < bestExtra) ||
				(exact == bestExact && extra == bestExtra && span < bestSpan) ||
				(exact == bestExact && extra == bestExtra && span == bestSpan && width < bestWidth)
			if better {
				bestRect = rect
				found = true
				bestExact = exact
				bestExtra = extra
				bestSpan = span
				bestWidth = width
			}
		}
	}
	return bestRect, found
}

func rectCenter(r image.Rectangle) image.Point {
	return image.Pt((r.Min.X+r.Max.X)/2, (r.Min.Y+r.Max.Y)/2)
}
