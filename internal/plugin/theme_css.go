package plugin

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/plugin/uiassets"
)

// Re-export AssetServer and CSS/SVG safety primitives from internal/plugin/uiassets.
type AssetServer = uiassets.AssetServer

var (
	NewAssetServer            = uiassets.NewAssetServer
	SanitizeSVG               = uiassets.SanitizeSVG
	ValidateThemeCSSSafety    = uiassets.ValidateThemeCSSSafety
	ValidateCSSTokenValue     = uiassets.ValidateCSSTokenValue
	validateSafeManifestAsset = uiassets.ValidateSafeManifestAsset
	safeJoin                  = uiassets.SafeJoin

	reTokenKey       = uiassets.ReTokenKey
	reSafeFontFamily = uiassets.ReSafeFontFamily
	reFontWeight     = uiassets.ReFontWeight
	reFontStyle      = uiassets.ReFontStyle
	reUnicodeRange   = uiassets.ReUnicodeRange
	reSafeAssetRel   = uiassets.ReSafeAssetRel
	reSchemePrefix   = uiassets.ReSchemePrefix
	isCSSIdentChar   = uiassets.IsCSSIdentChar
)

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
		if !reSafeFontFamily().MatchString(strings.TrimSpace(f.Family)) || strings.Contains(strings.ToLower(f.Family), "</style") {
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
			if err := ValidateThemeCSSSafety(string(cssRaw), filepath.Dir(cssPath)); err != nil {
				return fmt.Errorf("unsafe theme CSS %q: %w", th.Stylesheet, err)
			}
		}
	}
	return nil
}
