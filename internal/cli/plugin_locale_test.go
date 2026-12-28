package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestCLIPluginLocaleInitAndCheck(t *testing.T) {
	outDir := filepath.Join(t.TempDir(), "ko-pack")
	if err := cmdPluginLocale(i18n.EnUS, []string{"init", "ko-KR", "--out", outDir}); err != nil {
		t.Fatalf("plugin locale init failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "plugin.json")); err != nil {
		t.Fatalf("missing scaffolded plugin.json: %v", err)
	}
	if err := cmdPluginLocale(i18n.EnUS, []string{"check", outDir}); err != nil {
		t.Fatalf("plugin locale check failed on scaffolded pack: %v", err)
	}

	// Also verify official zh-TW and ja-JP reference packs via CLI `plugin locale check`.
	for _, rel := range []string{
		filepath.Join("..", "plugin", "testdata", "official.lang.zh-tw"),
		filepath.Join("..", "plugin", "testdata", "official.lang.ja-jp"),
	} {
		if err := cmdPluginLocale(i18n.EnUS, []string{"check", rel}); err != nil {
			t.Fatalf("CLI check(%s) failed: %v", rel, err)
		}
	}
}

func TestCLILinkEnableActivatesStaticLocalePackWithoutCrashSentinel(t *testing.T) {
	defer i18n.SetPluginCatalogs(nil)
	dataRoot := t.TempDir()
	jaDir, err := filepath.Abs(filepath.Join("..", "plugin", "testdata", "official.lang.ja-jp"))
	if err != nil {
		t.Fatal(err)
	}
	if code := Main([]string{"--data-root", dataRoot, "plugin", "link", jaDir}); code != 0 {
		t.Fatalf("plugin link exit code = %d", code)
	}
	if code := Main([]string{"--data-root", dataRoot, "plugin", "enable", "official.lang.ja-jp"}); code != 0 {
		t.Fatalf("plugin enable exit code = %d", code)
	}
	if plugin.DidLastStartupCrash(plugin.NewPluginsLayout(dataRoot).Root) {
		t.Fatal("CLI plugin manager left .initializing crash sentinel behind")
	}
	loc, err := run([]string{"--data-root", dataRoot, "--lang", "ja-JP", "--help"})
	if err != nil || loc != i18n.Locale("ja-JP") {
		t.Fatalf("run(--lang ja-JP --help) = (%q, %v), want (ja-JP, nil)", loc, err)
	}
}
