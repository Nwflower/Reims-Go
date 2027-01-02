// Package graphics builds tiny, self-consistent FyRun x86 test fixtures.
package graphics

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func Write(t testing.TB, dir string, version string) {
	t.Helper()
	write := func(rel, body string) {
		p := filepath.Join(dir, "share", "x86", rel)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var set strings.Builder
	set.WriteString("format = 1\n")
	for _, name := range []string{"Graft", "ReimsGraphics", "RgfxGate"} {
		exe := name + version
		write(name+".kext/Contents/MacOS/"+name, exe)
		write(name+".kext/Contents/Info.plist", fmt.Sprintf(`<plist version="1.0"><dict><key>CFBundleIdentifier</key><string>ai.aneesiqbal.%s</string><key>CFBundleExecutable</key><string>%s</string></dict></plist>`, name, name))
		fmt.Fprintf(&set, `[[kext]]
BundlePath="%s.kext"
ExecutablePath="Contents/MacOS/%s"
PlistPath="Contents/Info.plist"
Arch="x86_64"
MinKernel="20.0.0"
MaxKernel=""
sha256="%x"
`, name, name, sha256.Sum256([]byte(exe)))
	}
	write("set.toml", set.String())
}
