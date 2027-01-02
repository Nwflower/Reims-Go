package i18n

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	maxICUCacheEntries = 2048
	maxICUDepth        = 16
	maxICUTemplateLen  = 16384
)

var (
	icuCacheMu sync.RWMutex
	icuCache   = make(map[string][]icuNode, 256)
)

func cachedICUNodes(tmpl string) ([]icuNode, error) {
	icuCacheMu.RLock()
	if nodes, ok := icuCache[tmpl]; ok {
		icuCacheMu.RUnlock()
		return nodes, nil
	}
	icuCacheMu.RUnlock()

	nodes, err := parseICUNodes(tmpl)
	if err != nil {
		return nil, err
	}

	icuCacheMu.Lock()
	if len(icuCache) >= maxICUCacheEntries {
		icuCache = make(map[string][]icuNode, 256)
	}
	icuCache[tmpl] = nodes
	icuCacheMu.Unlock()
	return nodes, nil
}

func parseICUNodes(tmpl string) ([]icuNode, error) {
	if len(tmpl) > maxICUTemplateLen {
		return nil, fmt.Errorf("ICU template exceeds maximum length (%d bytes)", maxICUTemplateLen)
	}
	p := &icuParser{src: tmpl}
	nodes, err := p.parseNodes(false, false, 0)
	if err != nil {
		return nil, err
	}
	if p.pos < len(p.src) {
		return nil, fmt.Errorf("unexpected '}' at byte %d", p.pos)
	}
	return nodes, nil
}

// Vars holds named template arguments for lightweight ICU messages.
type Vars map[string]any

type icuNodeKind int

const (
	nodeText icuNodeKind = iota
	nodePound
	nodeVar
	nodeNumber
	nodePlural
	nodeSelect
)

type icuBranch struct {
	selector string
	nodes    []icuNode
}

type icuNode struct {
	kind      icuNodeKind
	text      string
	name      string
	precision int // -1 when unspecified, >=0 for .0 / .1 / .2
	branches  []icuBranch
}

// ParseICU parses a lightweight ICU MessageFormat string into an AST and returns
// the sorted, deduplicated list of referenced variable names.
//
// Supported forms:
//   - Plain text with ICU DOUBLE_OPTIONAL apostrophe quoting (” -> ', '{' -> literal {)
//   - {name}
//   - {name, number} and {name, number, .0|.1|.2}
//   - {name, plural, =0 {...} =1 {...} zero {...} one {...} two {...} few {...} many {...} other {...}}
//   - {name, select, key1 {...} other {...}}
//   - # inside plural branches (replaced with locale-formatted plural value)
func ParseICU(tmpl string) ([]icuNode, []string, error) {
	nodes, err := parseICUNodes(tmpl)
	if err != nil {
		return nil, nil, err
	}
	varSet := make(map[string]struct{})
	collectVars(nodes, varSet)
	vars := make([]string, 0, len(varSet))
	for k := range varSet {
		vars = append(vars, k)
	}
	sort.Strings(vars)
	return nodes, vars, nil
}

func collectVars(nodes []icuNode, out map[string]struct{}) {
	for _, n := range nodes {
		if n.name != "" {
			out[n.name] = struct{}{}
		}
		for _, b := range n.branches {
			collectVars(b.nodes, out)
		}
	}
}

type icuParser struct {
	src string
	pos int
}

func (p *icuParser) parseNodes(stopAtBrace, inPlural bool, depth int) ([]icuNode, error) {
	if depth > maxICUDepth {
		return nil, fmt.Errorf("ICU nesting depth exceeds maximum (%d)", maxICUDepth)
	}
	var nodes []icuNode
	var buf strings.Builder
	flush := func() {
		if buf.Len() > 0 {
			nodes = append(nodes, icuNode{kind: nodeText, text: buf.String()})
			buf.Reset()
		}
	}

	for p.pos < len(p.src) {
		ch := p.src[p.pos]
		if ch == '\'' {
			// ICU DOUBLE_OPTIONAL apostrophe rules:
			// '' -> literal '
			// '{', '}', '#' (when inPlural) -> quoted literal span until next '
			// Otherwise -> literal apostrophe (e.g. "Can't", "Don't").
			if p.pos+1 < len(p.src) && p.src[p.pos+1] == '\'' {
				buf.WriteByte('\'')
				p.pos += 2
				continue
			}
			if p.pos+1 < len(p.src) {
				next := p.src[p.pos+1]
				if next == '{' || next == '}' || (inPlural && next == '#') {
					p.pos++ // skip opening '
					for p.pos < len(p.src) {
						if p.src[p.pos] == '\'' {
							if p.pos+1 < len(p.src) && p.src[p.pos+1] == '\'' {
								buf.WriteByte('\'')
								p.pos += 2
								continue
							}
							p.pos++ // skip closing '
							break
						}
						buf.WriteByte(p.src[p.pos])
						p.pos++
					}
					continue
				}
			}
			buf.WriteByte('\'')
			p.pos++
			continue
		}

		if ch == '}' && stopAtBrace {
			flush()
			return nodes, nil
		}
		if ch == '}' && !stopAtBrace {
			return nil, fmt.Errorf("unmatched '}' at byte %d", p.pos)
		}
		if ch == '#' && inPlural {
			flush()
			nodes = append(nodes, icuNode{kind: nodePound})
			p.pos++
			continue
		}
		if ch == '{' {
			flush()
			node, err := p.parsePlaceholder(inPlural, depth+1)
			if err != nil {
				return nil, err
			}
			nodes = append(nodes, node)
			continue
		}

		buf.WriteByte(ch)
		p.pos++
	}

	if stopAtBrace {
		return nil, fmt.Errorf("unclosed '{' branch")
	}
	flush()
	return nodes, nil
}

func (p *icuParser) skipWS() {
	for p.pos < len(p.src) {
		switch p.src[p.pos] {
		case ' ', '\t', '\r', '\n':
			p.pos++
		default:
			return
		}
	}
}

func (p *icuParser) readIdent() string {
	start := p.pos
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.' || c == '=' {
			p.pos++
		} else {
			break
		}
	}
	return p.src[start:p.pos]
}

func (p *icuParser) parsePlaceholder(parentInPlural bool, depth int) (icuNode, error) {
	if depth > maxICUDepth {
		return icuNode{}, fmt.Errorf("ICU nesting depth exceeds maximum (%d)", maxICUDepth)
	}
	p.pos++ // skip '{'
	p.skipWS()
	name := p.readIdent()
	if name == "" {
		return icuNode{}, fmt.Errorf("empty placeholder name at byte %d", p.pos)
	}
	p.skipWS()
	if p.pos < len(p.src) && p.src[p.pos] == '}' {
		p.pos++
		return icuNode{kind: nodeVar, name: name, precision: -1}, nil
	}
	if p.pos >= len(p.src) || p.src[p.pos] != ',' {
		return icuNode{}, fmt.Errorf("expected ',' or '}' after %q at byte %d", name, p.pos)
	}
	p.pos++ // skip ','
	p.skipWS()
	fn := p.readIdent()
	p.skipWS()

	switch fn {
	case "number":
		prec := -1
		if p.pos < len(p.src) && p.src[p.pos] == ',' {
			p.pos++
			p.skipWS()
			style := p.readIdent()
			if strings.HasPrefix(style, ".") && len(style) > 1 {
				n, err := strconv.Atoi(style[1:])
				if err != nil || n < 0 || n > 6 {
					return icuNode{}, fmt.Errorf("invalid number style %q", style)
				}
				prec = n
			} else if style != "" {
				return icuNode{}, fmt.Errorf("unsupported number style %q", style)
			}
			p.skipWS()
		}
		if p.pos >= len(p.src) || p.src[p.pos] != '}' {
			return icuNode{}, fmt.Errorf("expected '}' closing number placeholder %q", name)
		}
		p.pos++
		return icuNode{kind: nodeNumber, name: name, precision: prec}, nil

	case "plural", "select":
		if p.pos >= len(p.src) || p.src[p.pos] != ',' {
			return icuNode{}, fmt.Errorf("expected ',' after %s in %q", fn, name)
		}
		p.pos++
		isPlural := fn == "plural"
		var branches []icuBranch
		hasOther := false
		for {
			p.skipWS()
			if p.pos < len(p.src) && p.src[p.pos] == '}' {
				p.pos++
				break
			}
			sel := p.readIdent()
			if sel == "" {
				return icuNode{}, fmt.Errorf("expected branch selector in %s %q at byte %d", fn, name, p.pos)
			}
			if sel == "other" {
				hasOther = true
			}
			p.skipWS()
			if p.pos >= len(p.src) || p.src[p.pos] != '{' {
				return icuNode{}, fmt.Errorf("expected '{' after branch %q in %q", sel, name)
			}
			p.pos++ // skip branch '{'
			childNodes, err := p.parseNodes(true, isPlural || parentInPlural, depth+1)
			if err != nil {
				return icuNode{}, err
			}
			if p.pos >= len(p.src) || p.src[p.pos] != '}' {
				return icuNode{}, fmt.Errorf("expected '}' closing branch %q in %q", sel, name)
			}
			p.pos++ // skip branch '}'
			branches = append(branches, icuBranch{selector: sel, nodes: childNodes})
		}
		if !hasOther {
			return icuNode{}, fmt.Errorf("%s placeholder %q must include an 'other' branch", fn, name)
		}
		kind := nodeSelect
		if isPlural {
			kind = nodePlural
		}
		return icuNode{kind: kind, name: name, branches: branches}, nil

	default:
		return icuNode{}, fmt.Errorf("unsupported ICU formatter %q in placeholder %q", fn, name)
	}
}

func isSafeExactInt(num float64) bool {
	return !math.IsNaN(num) && !math.IsInf(num, 0) && math.Abs(num) <= 9007199254740991 && num == math.Trunc(num)
}

// FormatICU evaluates an ICU template string for loc and vars.
// If requireAllVars is true (used for untrusted plugin overrides), referencing a
// variable missing from vars returns an error so the caller can fall back cleanly.
func FormatICU(loc Locale, tmpl string, vars Vars, requireAllVars bool) (string, error) {
	nodes, err := cachedICUNodes(tmpl)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	if err := evalNodes(&out, loc, nodes, vars, "", false, requireAllVars); err != nil {
		return "", err
	}
	return out.String(), nil
}

func evalNodes(out *strings.Builder, loc Locale, nodes []icuNode, vars Vars, poundVal string, hasPound, requireAllVars bool) error {
	for _, n := range nodes {
		switch n.kind {
		case nodeText:
			out.WriteString(n.text)
		case nodePound:
			if hasPound {
				out.WriteString(poundVal)
			} else {
				out.WriteByte('#')
			}
		case nodeVar:
			val, ok := vars[n.name]
			if !ok {
				if requireAllVars {
					return fmt.Errorf("missing variable %q", n.name)
				}
				out.WriteByte('{')
				out.WriteString(n.name)
				out.WriteByte('}')
				continue
			}
			out.WriteString(fmt.Sprint(val))
		case nodeNumber:
			val, ok := vars[n.name]
			if !ok {
				if requireAllVars {
					return fmt.Errorf("missing number variable %q", n.name)
				}
				out.WriteByte('{')
				out.WriteString(n.name)
				out.WriteByte('}')
				continue
			}
			num, ok := toFloat64(val)
			if !ok {
				out.WriteString(fmt.Sprint(val))
				continue
			}
			out.WriteString(FormatNumber(loc, num, n.precision))
		case nodePlural:
			val, ok := vars[n.name]
			if !ok {
				if requireAllVars {
					return fmt.Errorf("missing plural variable %q", n.name)
				}
				val = 0
			}
			num, ok := toFloat64(val)
			if !ok {
				num = 0
			}
			exactKey := ""
			if isSafeExactInt(num) {
				exactKey = fmt.Sprintf("=%d", int64(num))
			}
			cat := SelectPluralCategory(loc, num)
			chosen := matchBranch(n.branches, exactKey, cat)
			numStr := FormatNumber(loc, num, -1)
			if err := evalNodes(out, loc, chosen, vars, numStr, true, requireAllVars); err != nil {
				return err
			}
		case nodeSelect:
			val, ok := vars[n.name]
			if !ok && requireAllVars {
				return fmt.Errorf("missing select variable %q", n.name)
			}
			sel := ""
			if ok && val != nil {
				sel = fmt.Sprint(val)
			}
			chosen := matchBranch(n.branches, sel, "")
			if err := evalNodes(out, loc, chosen, vars, poundVal, hasPound, requireAllVars); err != nil {
				return err
			}
		}
	}
	return nil
}

func matchBranch(branches []icuBranch, exact, category string) []icuNode {
	if exact != "" {
		for _, b := range branches {
			if b.selector == exact {
				return b.nodes
			}
		}
	}
	if category != "" {
		for _, b := range branches {
			if b.selector == category {
				return b.nodes
			}
		}
	}
	for _, b := range branches {
		if b.selector == "other" {
			return b.nodes
		}
	}
	if len(branches) > 0 {
		return branches[len(branches)-1].nodes
	}
	return nil
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	case int16:
		return float64(x), true
	case int8:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint64:
		return float64(x), true
	case uint32:
		return float64(x), true
	case uint16:
		return float64(x), true
	case uint8:
		return float64(x), true
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

// FormatNumber formats a numeric value respecting locale decimal separators.
func FormatNumber(loc Locale, n float64, precision int) string {
	var raw string
	if precision >= 0 {
		raw = strconv.FormatFloat(n, 'f', precision, 64)
	} else if n == math.Trunc(n) && math.Abs(n) < 1e15 {
		raw = strconv.FormatInt(int64(n), 10)
	} else {
		raw = strconv.FormatFloat(n, 'f', -1, 64)
	}
	if usesCommaDecimal(loc) {
		raw = strings.Replace(raw, ".", ",", 1)
	}
	return raw
}

func usesCommaDecimal(loc Locale) bool {
	lang := primarySubtag(string(loc))
	switch lang {
	case "de", "fr", "es", "it", "pt", "nl", "pl", "ru", "uk", "cs", "sk", "sv", "da", "fi", "no", "nb", "nn", "tr", "vi", "id":
		return true
	default:
		return false
	}
}

// SelectPluralCategory implements compact CLDR cardinal plural rules across
// East Asian, Germanic/Romance, Slavic, and Arabic language families.
func SelectPluralCategory(loc Locale, n float64) string {
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return "other"
	}
	abs := math.Abs(n)
	isInt := isSafeExactInt(abs)
	var i, i10, i100 int64
	if isInt {
		i = int64(abs)
		i10 = i % 10
		i100 = i % 100
	}

	tag := strings.ToLower(string(loc))
	lang := primarySubtag(tag)

	switch lang {
	case "zh", "ja", "ko", "vi", "th", "id", "ms", "tr":
		return "other"
	case "fr", "hi":
		if n >= 0 && n < 2 {
			return "one"
		}
		return "other"
	case "pt":
		if strings.HasPrefix(tag, "pt-br") {
			if isInt && (i == 0 || i == 1) {
				return "one"
			}
			return "other"
		}
		if isInt && i == 1 {
			return "one"
		}
		return "other"
	case "ru", "uk", "be":
		if !isInt {
			return "other"
		}
		if i10 == 1 && i100 != 11 {
			return "one"
		}
		if i10 >= 2 && i10 <= 4 && (i100 < 12 || i100 > 14) {
			return "few"
		}
		if i10 == 0 || (i10 >= 5 && i10 <= 9) || (i100 >= 11 && i100 <= 14) {
			return "many"
		}
		return "other"
	case "pl":
		if !isInt {
			return "other"
		}
		if i == 1 {
			return "one"
		}
		if i10 >= 2 && i10 <= 4 && (i100 < 12 || i100 > 14) {
			return "few"
		}
		return "many"
	case "cs", "sk":
		if !isInt {
			return "many"
		}
		if i == 1 {
			return "one"
		}
		if i >= 2 && i <= 4 {
			return "few"
		}
		return "other"
	case "ar":
		if !isInt {
			return "other"
		}
		switch {
		case i == 0:
			return "zero"
		case i == 1:
			return "one"
		case i == 2:
			return "two"
		case i100 >= 3 && i100 <= 10:
			return "few"
		case i100 >= 11 && i100 <= 99:
			return "many"
		default:
			return "other"
		}
	default:
		// English, German, Spanish, Italian, Dutch, Nordic, etc.
		if isInt && i == 1 {
			return "one"
		}
		return "other"
	}
}

var pseudoAccentMap = map[rune]rune{
	'a': 'à', 'b': 'ƀ', 'c': 'č', 'd': 'ď', 'e': 'ë', 'f': 'ƒ', 'g': 'ğ',
	'h': 'ĥ', 'i': 'î', 'j': 'ĵ', 'k': 'ķ', 'l': 'ľ', 'm': 'ɱ', 'n': 'ñ',
	'o': 'ô', 'p': 'þ', 'q': 'ǫ', 'r': 'ŕ', 's': 'ś', 't': 'ť', 'u': 'ü',
	'v': 'ṽ', 'w': 'ŵ', 'x': 'ẋ', 'y': 'ÿ', 'z': 'ž',
	'A': 'À', 'B': 'Ɓ', 'C': 'Č', 'D': 'Ď', 'E': 'Ë', 'F': 'Ƒ', 'G': 'Ğ',
	'H': 'Ĥ', 'I': 'Î', 'J': 'Ĵ', 'K': 'Ķ', 'L': 'Ľ', 'M': 'Ṁ', 'N': 'Ñ',
	'O': 'Ô', 'P': 'Þ', 'Q': 'Ǫ', 'R': 'Ŕ', 'S': 'Š', 'T': 'Ť', 'U': 'Ü',
	'V': 'Ṽ', 'W': 'Ŵ', 'X': 'Ẋ', 'Y': 'Ÿ', 'Z': 'Ž',
}

// PseudoLocalize transforms an English ICU template into an expanded, accented
// pseudo-locale string ("en-XA") wrapped in ⟦ ... ⟧ while preserving {vars}, #,
// and ICU branch syntax intact.
func PseudoLocalize(enTmpl string) string {
	nodes, err := cachedICUNodes(enTmpl)
	if err != nil {
		return "⟦" + enTmpl + "⟧"
	}
	totalRunes := countTextRunes(nodes)
	padCount := int(math.Ceil(float64(totalRunes) * 0.35))
	if totalRunes > 0 && totalRunes <= 8 {
		padCount = max(4, int(math.Ceil(float64(totalRunes)*0.85)))
	}
	return "⟦" + serializePseudoNodes(nodes, padCount, true) + "⟧"
}

func countTextRunes(nodes []icuNode) int {
	n := 0
	for _, nd := range nodes {
		if nd.kind == nodeText {
			n += utf8.RuneCountInString(nd.text)
		}
	}
	return n
}

func accentText(s string) string {
	var b strings.Builder
	b.Grow(len(s) * 2)
	for _, r := range s {
		if mapped, ok := pseudoAccentMap[r]; ok {
			b.WriteRune(mapped)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func serializePseudoNodes(nodes []icuNode, padCount int, isTop bool) string {
	var b strings.Builder
	for _, nd := range nodes {
		switch nd.kind {
		case nodeText:
			b.WriteString(escapeICUText(accentText(nd.text)))
		case nodePound:
			b.WriteByte('#')
		case nodeVar:
			b.WriteByte('{')
			b.WriteString(nd.name)
			b.WriteByte('}')
		case nodeNumber:
			if nd.precision >= 0 {
				fmt.Fprintf(&b, "{%s, number, .%d}", nd.name, nd.precision)
			} else {
				b.WriteByte('{')
				b.WriteString(nd.name)
				b.WriteString(", number}")
			}
		case nodePlural, nodeSelect:
			fn := "select"
			if nd.kind == nodePlural {
				fn = "plural"
			}
			b.WriteByte('{')
			b.WriteString(nd.name)
			b.WriteString(", ")
			b.WriteString(fn)
			b.WriteString(", ")
			for i, br := range nd.branches {
				if i > 0 {
					b.WriteByte(' ')
				}
				brPad := 0
				if isTop && totalRunesZero(nodes) {
					rc := countTextRunes(br.nodes)
					brPad = max(3, int(math.Ceil(float64(rc)*0.35)))
				}
				b.WriteString(br.selector)
				b.WriteString(" {")
				b.WriteString(serializePseudoNodes(br.nodes, brPad, false))
				b.WriteByte('}')
			}
			b.WriteByte('}')
		}
	}
	if padCount > 0 {
		b.WriteByte(' ')
		b.WriteString(strings.Repeat("·", padCount))
	}
	return b.String()
}

func escapeICUText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			b.WriteString("''")
		case '{', '}', '#':
			b.WriteByte('\'')
			b.WriteByte(s[i])
			b.WriteByte('\'')
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func totalRunesZero(nodes []icuNode) bool {
	return countTextRunes(nodes) == 0
}
