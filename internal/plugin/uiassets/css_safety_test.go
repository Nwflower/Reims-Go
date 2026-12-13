package uiassets

import "testing"

func TestValidateThemeCSSSafetyRejectsInvalidBackslashEscapes(t *testing.T) {
	cases := []struct {
		name string
		css  string
	}{
		{
			name: "trailing backslash at EOF",
			css:  `\`,
		},
		{
			name: "backslash before LF",
			css:  "body { color: red; } \\\n",
		},
		{
			name: "backslash before CRLF",
			css:  "body { color: red; } \\\r\n",
		},
		{
			name: "backslash before LF inside image-set",
			css:  "body { background: image-set(\\\n); }",
		},
		{
			name: "backslash before CR inside image-set",
			css:  "body { background: image-set(\\\r); }",
		},
		{
			name: "trailing backslash inside image-set",
			css:  `body { background: image-set(\`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateThemeCSSSafety(tc.css, ""); err == nil {
				t.Fatalf("ValidateThemeCSSSafety(%q) expected error, got nil", tc.css)
			}
		})
	}
}

func TestValidateThemeCSSSafetyAllowsValidEscapes(t *testing.T) {
	valid := []string{
		`.a\31 { color: red; }`,
		`body { background: image-set("assets/bg.png" 1x); }`,
	}
	for _, css := range valid {
		if err := ValidateThemeCSSSafety(css, ""); err != nil {
			t.Fatalf("ValidateThemeCSSSafety(%q) unexpected error: %v", css, err)
		}
	}
}
