package plugin

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	reTokenKey        = regexp.MustCompile(`^--[a-z0-9][a-z0-9-]*$`)
	reSafeFontFamily  = regexp.MustCompile(`^[\p{L}\p{N} _-]{1,80}$`)
	reFontWeight      = regexp.MustCompile(`^[0-9a-zA-Z\s-]+$`)
	reFontStyle       = regexp.MustCompile(`^(normal|italic|oblique(\s+-?[0-9]+(\.[0-9]+)?deg)?)$`)
	reUnicodeRange    = regexp.MustCompile(`^[U+0-9a-fA-F?,\s-]+$`)
	reSafeAssetRel    = regexp.MustCompile(`^[a-zA-Z0-9._/@ -]+$`)
	reSchemePrefix    = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
)

// ValidateThemeCSSSafety rejects unbalanced braces, unclosed strings/comments,
// CSS-escaped url()/image-set()/expression() bypasses, remote @import, and
// external or unsafe data: URLs.
func ValidateThemeCSSSafety(css string) error {
	return ValidateThemeCSSSafetyInDir(css, "")
}

// ValidateThemeCSSSafetyInDir performs ValidateThemeCSSSafety and, when rootDir
// is non-empty, also verifies that every relative url()/@import resolves to an
// existing file inside rootDir.
func ValidateThemeCSSSafetyInDir(css, rootDir string) error {
	if strings.Contains(strings.ToLower(css), "</style") {
		return errors.New("theme stylesheet cannot contain </style")
	}
	n := len(css)
	i := 0
	braceDepth := 0

	skipWSAndComments := func() error {
		for i < n {
			if css[i] == ' ' || css[i] == '\t' || css[i] == '\r' || css[i] == '\n' || css[i] == '\f' {
				i++
				continue
			}
			if i+1 < n && css[i] == '/' && css[i+1] == '*' {
				end := strings.Index(css[i+2:], "*/")
				if end < 0 {
					return errors.New("unclosed CSS comment in theme stylesheet")
				}
				i += 2 + end + 2
				continue
			}
			break
		}
		return nil
	}

	readString := func(quote byte) (string, error) {
		i++ // consume opening quote
		var b strings.Builder
		for i < n {
			c := css[i]
			if c == '\n' || c == '\r' || c == '\f' {
				return "", errors.New("unclosed CSS string literal")
			}
			if c == quote {
				i++
				return b.String(), nil
			}
			if c == '\\' {
				i++
				if i >= n {
					return "", errors.New("dangling escape in CSS string")
				}
				if css[i] == '\n' || css[i] == '\r' || css[i] == '\f' {
					if css[i] == '\r' && i+1 < n && css[i+1] == '\n' {
						i += 2
					} else {
						i++
					}
					continue
				}
				r, next := decodeCSSEscape(css, i)
				b.WriteRune(r)
				i = next
				continue
			}
			b.WriteByte(c)
			i++
		}
		return "", errors.New("unclosed CSS string literal")
	}

	readIdent := func() string {
		var b strings.Builder
		for i < n {
			c := css[i]
			if c == '\\' && i+1 < n && css[i+1] != '\n' && css[i+1] != '\r' {
				r, next := decodeCSSEscape(css, i+1)
				b.WriteRune(r)
				i = next
				continue
			}
			if isCSSIdentChar(c) {
				b.WriteByte(c)
				i++
				continue
			}
			break
		}
		return b.String()
	}

	readURLArg := func() (string, error) {
		if err := skipWSAndComments(); err != nil {
			return "", err
		}
		if i >= n {
			return "", errors.New("unclosed url() in theme stylesheet")
		}
		if css[i] == '"' || css[i] == '\'' {
			val, err := readString(css[i])
			if err != nil {
				return "", err
			}
			if err := skipWSAndComments(); err != nil {
				return "", err
			}
			if i >= n || css[i] != ')' {
				return "", errors.New("malformed url() in theme stylesheet")
			}
			i++ // consume ')'
			return val, nil
		}
		var b strings.Builder
		for i < n {
			c := css[i]
			if c == ')' {
				i++
				return strings.TrimSpace(b.String()), nil
			}
			if c == '(' || c == '"' || c == '\'' || c == '\n' || c == '\r' {
				return "", errors.New("malformed unquoted url() in theme stylesheet")
			}
			if c == '\\' {
				if i+1 >= n {
					return "", errors.New("dangling escape in url()")
				}
				r, next := decodeCSSEscape(css, i+1)
				b.WriteRune(r)
				i = next
				continue
			}
			b.WriteByte(c)
			i++
		}
		return "", errors.New("unclosed url() in theme stylesheet")
	}

	for i < n {
		if err := skipWSAndComments(); err != nil {
			return err
		}
		if i >= n {
			break
		}
		c := css[i]
		switch {
		case c == '{':
			braceDepth++
			i++
		case c == '}':
			braceDepth--
			if braceDepth < 0 {
				return errors.New("unbalanced '}' in theme stylesheet (layer breakout blocked)")
			}
			i++
		case c == '"' || c == '\'':
			if _, err := readString(c); err != nil {
				return err
			}
		case c == '@':
			i++
			atName := strings.ToLower(readIdent())
			if atName == "import" {
				if err := skipWSAndComments(); err != nil {
					return err
				}
				var target string
				var err error
				if i < n && (css[i] == '"' || css[i] == '\'') {
					target, err = readString(css[i])
					if err != nil {
						return err
					}
				} else {
					fn := strings.ToLower(readIdent())
					if fn != "url" || i >= n || css[i] != '(' {
						return errors.New("@import syntax not allowed in theme stylesheet")
					}
					i++ // '('
					target, err = readURLArg()
					if err != nil {
						return err
					}
				}
				if err := validateCSSResourceURL(target, rootDir, true); err != nil {
					return fmt.Errorf("@import %q forbidden: %w", target, err)
				}
			}
		case isCSSIdentStart(c) || c == '\\':
			ident := strings.ToLower(readIdent())
			if i < n && css[i] == '(' {
				switch ident {
				case "expression":
					return errors.New("CSS expression() is forbidden in theme stylesheets")
				case "url", "src":
					i++ // consume '('
					u, err := readURLArg()
					if err != nil {
						return err
					}
					if err := validateCSSResourceURL(u, rootDir, false); err != nil {
						return err
					}
				case "image-set", "-webkit-image-set":
					i++ // consume '('
					if err := validateImageSetArgs(css, &i, rootDir, skipWSAndComments, readString, readIdent, readURLArg); err != nil {
						return err
					}
				default:
					i++ // consume '('
				}
			}
		default:
			i++
		}
	}

	if braceDepth != 0 {
		return errors.New("unbalanced '{' in theme stylesheet")
	}
	return nil
}

func validateImageSetArgs(
	css string,
	idx *int,
	rootDir string,
	skipWS func() error,
	readString func(byte) (string, error),
	readIdent func() string,
	readURLArg func() (string, error),
) error {
	depth := 1
	n := len(css)
	for *idx < n && depth > 0 {
		if err := skipWS(); err != nil {
			return err
		}
		if *idx >= n {
			break
		}
		c := css[*idx]
		switch {
		case c == ')':
			depth--
			*idx++
		case c == '(':
			depth++
			*idx++
		case c == '"' || c == '\'':
			s, err := readString(c)
			if err != nil {
				return err
			}
			// Bare strings inside image-set() are URLs unless inside type("...").
			if depth == 1 {
				if err := validateCSSResourceURL(s, rootDir, false); err != nil {
					return err
				}
			}
		case isCSSIdentStart(c) || c == '\\':
			fn := strings.ToLower(readIdent())
			if *idx < n && css[*idx] == '(' {
				switch fn {
				case "url", "src":
					*idx++
					u, err := readURLArg()
					if err != nil {
						return err
					}
					if err := validateCSSResourceURL(u, rootDir, false); err != nil {
						return err
					}
				case "image-set", "-webkit-image-set":
					*idx++
					if err := validateImageSetArgs(css, idx, rootDir, skipWS, readString, readIdent, readURLArg); err != nil {
						return err
					}
				default:
					depth++
					*idx++
				}
			}
		default:
			*idx++
		}
	}
	if depth != 0 {
		return errors.New("unclosed image-set() in theme stylesheet")
	}
	return nil
}

func validateCSSResourceURL(rawURL, rootDir string, isImport bool) error {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		if isImport {
			return errors.New("empty @import URL")
		}
		return nil
	}
	if strings.ContainsAny(u, "\r\n\x00") {
		return errors.New("control characters in CSS URL")
	}
	lower := strings.ToLower(u)
	if strings.HasPrefix(lower, "//") {
		return fmt.Errorf("external protocol-relative URL %q is forbidden", u)
	}
	if strings.HasPrefix(lower, "data:") {
		if isImport {
			return errors.New("data: URL forbidden in @import")
		}
		allowedData := []string{
			"data:image/png;", "data:image/png,",
			"data:image/jpeg;", "data:image/jpeg,",
			"data:image/webp;", "data:image/webp,",
			"data:image/gif;", "data:image/gif,",
			"data:font/woff2;", "data:font/woff;",
		}
		for _, pfx := range allowedData {
			if strings.HasPrefix(lower, pfx) {
				return nil
			}
		}
		return fmt.Errorf("unsafe data: URL %q is forbidden in theme stylesheets", u)
	}
	if reSchemePrefix.MatchString(u) {
		return fmt.Errorf("external/scheme URL %q is forbidden in theme stylesheets", u)
	}
	// Strip query/fragment for path validation.
	pathOnly := u
	if q := strings.IndexAny(pathOnly, "?#"); q >= 0 {
		pathOnly = pathOnly[:q]
	}
	if pathOnly == "" {
		// Fragment-only URL like url(#clip) — allowed for SVG/local refs, not @import.
		if isImport {
			return errors.New("fragment URL forbidden in @import")
		}
		return nil
	}
	if strings.HasPrefix(pathOnly, "/") || strings.Contains(pathOnly, "\\") {
		return fmt.Errorf("absolute or backslash path %q is forbidden in theme stylesheets", u)
	}
	for _, seg := range strings.Split(pathOnly, "/") {
		if seg == ".." {
			return fmt.Errorf("path traversal %q is forbidden in theme stylesheets", u)
		}
	}
	if rootDir != "" {
		full, err := safeJoin(rootDir, pathOnly)
		if err != nil {
			return err
		}
		st, err := os.Stat(full)
		if err != nil || st.IsDir() {
			return fmt.Errorf("theme CSS asset %q not found in package", pathOnly)
		}
	}
	return nil
}

// ValidateCSSTokenValue checks a single CSS custom property or seed value to
// ensure it cannot break out of a declaration, close @layer, or load external URLs.
func ValidateCSSTokenValue(val string) error {
	if strings.ContainsAny(val, "\r\n\x00{};") || strings.HasSuffix(strings.TrimSpace(val), `\`) {
		return fmt.Errorf("CSS token value %q contains forbidden characters", val)
	}
	if strings.Contains(val, "/*") || strings.Contains(val, "*/") {
		return fmt.Errorf("CSS token value %q must not contain CSS comments", val)
	}
	decoded := strings.ToLower(decodeAllCSSEscapes(val))
	for _, bad := range []string{"</style", "url(", "src(", "image-set(", "-webkit-image-set(", "expression(", "@import", "javascript:", "data:", "http://", "https://", "//"} {
		if strings.Contains(decoded, bad) {
			return fmt.Errorf("CSS token value %q contains forbidden construct %q", val, bad)
		}
	}
	return nil
}

// ValidateThemeContribution validates all theme manifest fields (tokens, seeds,
// fonts, background, and stylesheet) so untrusted strings cannot inject CSS.
func ValidateThemeContribution(th ThemeContribution, rootDir string) error {
	for k, v := range th.Tokens {
		if !reTokenKey.MatchString(k) {
			return fmt.Errorf("invalid theme token key %q", k)
		}
		if err := ValidateCSSTokenValue(v); err != nil {
			return fmt.Errorf("theme token %q: %w", k, err)
		}
	}
	for k, v := range th.DarkTokens {
		if !reTokenKey.MatchString(k) {
			return fmt.Errorf("invalid theme darkToken key %q", k)
		}
		if err := ValidateCSSTokenValue(v); err != nil {
			return fmt.Errorf("theme darkToken %q: %w", k, err)
		}
	}
	for k, v := range th.Seeds {
		if err := ValidateCSSTokenValue(v); err != nil {
			return fmt.Errorf("theme seed %q: %w", k, err)
		}
	}
	for _, sc := range th.Schemes {
		for k, v := range sc.Seeds {
			if err := ValidateCSSTokenValue(v); err != nil {
				return fmt.Errorf("theme scheme %q seed %q: %w", sc.ID, k, err)
			}
		}
	}
	for _, r := range th.DeriveRules {
		if !reTokenKey.MatchString(r.Token) {
			return fmt.Errorf("invalid deriveRule token %q", r.Token)
		}
	}
	if th.Background != "" {
		if err := validateSafeManifestAsset(th.Background, rootDir); err != nil {
			return fmt.Errorf("theme background %q: %w", th.Background, err)
		}
	}
	if th.BrandMark != "" {
		if err := validateSafeManifestAsset(th.BrandMark, rootDir); err != nil {
			return fmt.Errorf("theme brandMark %q: %w", th.BrandMark, err)
		}
	}
	if th.UIScript != "" {
		if err := validateSafeManifestAsset(th.UIScript, rootDir); err != nil {
			return fmt.Errorf("theme uiScript %q: %w", th.UIScript, err)
		}
	}
	for k, asset := range th.Icons {
		if err := validateSafeManifestAsset(asset, rootDir); err != nil {
			return fmt.Errorf("theme icon %q (%q): %w", k, asset, err)
		}
	}
	for k, asset := range th.Sounds {
		if err := validateSafeManifestAsset(asset, rootDir); err != nil {
			return fmt.Errorf("theme sound %q (%q): %w", k, asset, err)
		}
	}
	for _, dec := range th.Decorations {
		for _, st := range dec.States {
			if st.Asset != "" {
				if err := validateSafeManifestAsset(st.Asset, rootDir); err != nil {
					return fmt.Errorf("theme decoration %q asset %q: %w", dec.ID, st.Asset, err)
				}
			}
			for _, fr := range st.Frames {
				if err := validateSafeManifestAsset(fr, rootDir); err != nil {
					return fmt.Errorf("theme decoration %q frame %q: %w", dec.ID, fr, err)
				}
			}
		}
	}
	for _, f := range th.Fonts {
		if !reSafeFontFamily.MatchString(strings.TrimSpace(f.Family)) || strings.Contains(strings.ToLower(f.Family), "</style") {
			return fmt.Errorf("invalid theme font family %q", f.Family)
		}
		if err := validateSafeManifestAsset(f.File, rootDir); err != nil {
			return fmt.Errorf("theme font file %q: %w", f.File, err)
		}
		if f.Weight != "" && !reFontWeight.MatchString(f.Weight) {
			return fmt.Errorf("invalid theme font weight %q", f.Weight)
		}
		if f.Style != "" && !reFontStyle.MatchString(strings.TrimSpace(f.Style)) {
			return fmt.Errorf("invalid theme font style %q", f.Style)
		}
		if f.UnicodeRange != "" && !reUnicodeRange.MatchString(f.UnicodeRange) {
			return fmt.Errorf("invalid theme font unicodeRange %q", f.UnicodeRange)
		}
	}
	if th.Stylesheet != "" {
		if rootDir != "" {
			cssPath, err := safeJoin(rootDir, th.Stylesheet)
			if err != nil {
				return fmt.Errorf("invalid theme stylesheet path: %w", err)
			}
			cssRaw, err := os.ReadFile(cssPath)
			if err != nil {
				return fmt.Errorf("missing theme stylesheet %q: %w", th.Stylesheet, err)
			}
			// Relative url() inside stylesheet resolves relative to stylesheet's dir;
			// verify inside package rootDir as well.
			if err := ValidateThemeCSSSafetyInDir(string(cssRaw), filepath.Dir(cssPath)); err != nil {
				return fmt.Errorf("unsafe theme CSS %q: %w", th.Stylesheet, err)
			}
		}
	}
	return nil
}

func validateSafeManifestAsset(rel, rootDir string) error {
	if rel == "" {
		return errors.New("empty asset path")
	}
	if strings.ContainsAny(rel, "\"'\\;{}()\r\n\x00") || !reSafeAssetRel.MatchString(rel) {
		return errors.New("asset path contains forbidden characters")
	}
	if strings.HasPrefix(rel, "/") || reSchemePrefix.MatchString(rel) {
		return errors.New("asset path must be package-relative")
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." {
			return errors.New("path traversal in asset path")
		}
	}
	if rootDir != "" {
		full, err := safeJoin(rootDir, rel)
		if err != nil {
			return err
		}
		st, err := os.Stat(full)
		if err != nil || st.IsDir() {
			return errors.New("asset file not found in package")
		}
	}
	return nil
}

func decodeCSSEscape(s string, pos int) (rune, int) {
	n := len(s)
	if pos >= n {
		return 0xFFFD, pos
	}
	if isHexByte(s[pos]) {
		start := pos
		for pos < n && pos-start < 6 && isHexByte(s[pos]) {
			pos++
		}
		code, err := strconv.ParseInt(s[start:pos], 16, 32)
		// CSS spec: one optional whitespace char after hex escape is consumed.
		if pos < n {
			if s[pos] == '\r' && pos+1 < n && s[pos+1] == '\n' {
				pos += 2
			} else if s[pos] == ' ' || s[pos] == '\t' || s[pos] == '\n' || s[pos] == '\r' || s[pos] == '\f' {
				pos++
			}
		}
		if err != nil || code <= 0 || code > unicode.MaxRune {
			return 0xFFFD, pos
		}
		return rune(code), pos
	}
	return rune(s[pos]), pos + 1
}

func decodeAllCSSEscapes(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '\\' && i+1 < len(s) {
			r, next := decodeCSSEscape(s, i+1)
			b.WriteRune(r)
			i = next
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func isHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isCSSIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c == '-' || c >= 0x80
}

func isCSSIdentChar(c byte) bool {
	return isCSSIdentStart(c) || (c >= '0' && c <= '9')
}
