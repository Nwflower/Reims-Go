package opencore

import (
	"bytes"
	"strings"
	"testing"
)

func TestDiagnosticArgsScopedAndIdempotent(t *testing.T) {
	const old = "keepsyms=1 vti=9 serial=0 debug=0x10"
	src := []byte(`<plist><dict><key>boot-args</key><string>unrelated</string><key>NVRAM</key><dict><key>Add</key><dict><key>` + AppleNVRAMGUID + `</key><dict><key>boot-args</key><string>` + old + `</string></dict></dict></dict></dict></plist>`)
	want := strings.Replace(string(src), old, "keepsyms=1 vti=9 -v serial=3 debug=0x100", 1)
	got, changed, err := diagnosticArgs(src)
	if err != nil || !changed || string(got) != want || !bytes.Contains(src, []byte(old)) {
		t.Fatalf("%s %v %v", got, changed, err)
	}
	if _, again, err := diagnosticArgs(got); err != nil || again {
		t.Fatalf("not idempotent: %v", err)
	}
	if _, _, err := diagnosticArgs([]byte("<plist><dict/></plist>")); err == nil {
		t.Fatal("missing boot-args accepted")
	}
}
