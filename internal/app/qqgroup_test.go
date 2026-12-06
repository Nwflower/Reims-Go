package app

import (
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParseQQGroupRedirect(t *testing.T) {
	loc := "https://qun.qq.com/universal-share/share?ac=1&authKey=0gmB8kE9XLpaQhm%2FxA2hrXECer6N8BpXCVjjDbYXyVdxHFmXNqtpw2ffMdFhqYKU&busi_data=eyJncm91cENvZGUiOiIxMTM2MDQyNzQ0IiwidG9rZW4iOiJ0ZXN0IiwidWluIjoiMTIzIn0%3D&svctype=5"
	auth, err := parseQQGroupRedirect(loc)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if auth.groupCode != "1136042744" {
		t.Fatalf("groupCode = %q, want 1136042744", auth.groupCode)
	}
	if auth.authKey != "0gmB8kE9XLpaQhm/xA2hrXECer6N8BpXCVjjDbYXyVdxHFmXNqtpw2ffMdFhqYKU" {
		t.Fatalf("authKey = %q", auth.authKey)
	}

	if _, err := parseQQGroupRedirect("http://qun.qq.com/universal-share/share?authKey=abc"); err == nil {
		t.Fatal("expected error for non-HTTPS redirect")
	}
	if _, err := parseQQGroupRedirect("https://qun.qq.com/universal-share/share?ac=1"); err == nil {
		t.Fatal("expected error when authKey is missing")
	}
}

func TestBuildQQGroupSchemeURL(t *testing.T) {
	ts := time.UnixMilli(1730000000123)
	got := buildQQGroupSchemeURL("1136042744", "key/with+chars", ts)
	const prefix = "tencent://groupwpa/?subcmd=all&param="
	const suffix = "&jump_from="
	if !strings.HasPrefix(got, prefix) || !strings.HasSuffix(got, suffix) {
		t.Fatalf("unexpected scheme URL: %q", got)
	}
	hexPart := strings.TrimSuffix(strings.TrimPrefix(got, prefix), suffix)
	if hexPart != strings.ToUpper(hexPart) {
		t.Fatalf("expected uppercase hex param, got %q", hexPart)
	}
	raw, err := hex.DecodeString(hexPart)
	if err != nil {
		t.Fatalf("decode hex: %v", err)
	}
	var param qqGroupWPAParam
	if err := json.Unmarshal(raw, &param); err != nil {
		t.Fatalf("unmarshal param: %v", err)
	}
	if param.GroupUin != "1136042744" || param.TimeStamp != 1730000000123 || param.AuthKey != "key/with+chars" || param.Auth != "" {
		t.Fatalf("unexpected decoded param: %+v", param)
	}
}

func TestValidateQQGroupProtocolURL(t *testing.T) {
	invite := buildQQGroupSchemeURL(qqGroupID, "test-key", time.UnixMilli(1))
	if got, err := validateQQGroupProtocolURL(" " + invite + " "); err != nil || got != invite {
		t.Fatalf("validate invite = %q, %v", got, err)
	}
	for _, raw := range []string{qqGroupShortURL, "tencent://message/?uin=123", "tencent://groupwpa/other?param=123", invite + "\x00extra"} {
		if _, err := validateQQGroupProtocolURL(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}

func TestExtractCommandExecutable(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`"D:\Program Files\Tencent\QQNT\versions\9.9.37-54395\resources\app\timwp.exe" "%1"`, `D:\Program Files\Tencent\QQNT\versions\9.9.37-54395\resources\app\timwp.exe`},
		{`C:\QQ\timwp.exe "%1"`, `C:\QQ\timwp.exe`},
		{`  `, ``},
	}
	for _, tc := range cases {
		if got := extractCommandExecutable(tc.in); got != tc.want {
			t.Errorf("extractCommandExecutable(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
