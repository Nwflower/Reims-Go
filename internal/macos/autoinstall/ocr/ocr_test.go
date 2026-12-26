package ocr

import (
	"testing"
)

func TestLanguageListSupports(t *testing.T) {
	if tag, ok := LanguageListSupports([]string{"zh-Hans-CN"}, "zh-hans"); !ok || tag != "zh-Hans-CN" {
		t.Fatalf("expected zh-Hans-CN to match zh-hans, got %q %v", tag, ok)
	}
	if tag, ok := LanguageListSupports([]string{"zh-Hans-CN"}, "en"); !ok || tag != "zh-Hans-CN" {
		t.Fatalf("expected zh-Hans-CN to also support en, got %q %v", tag, ok)
	}
	if _, ok := LanguageListSupports([]string{"en-US"}, "zh-hans"); ok {
		t.Fatal("en-US alone must not claim zh-hans support")
	}
}

func TestRequiredLangPrefix(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{"zh-Hans:0", "zh-hans"},
		{"zh-Hant:0", "zh-hant"},
		{"zh-TW", "zh-hant"},
		{"ja:0", "ja"},
		{"ko:0", "ko"},
		{"en-US:0", "en"},
	} {
		if got := RequiredLangPrefix(tc.in); got != tc.want {
			t.Errorf("RequiredLangPrefix(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
