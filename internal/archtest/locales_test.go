package archtest

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var stringLiteral = regexp.MustCompile("[\"'`]([A-Za-z0-9_.-]+)(?:[\"'`]|[$]{|%s)")

// Every message costs a translation in every language pack, so one that no
// code shows must go. A key also counts as used when code builds it from a
// literal prefix, such as "cli.start." + step.
func TestCatalogHasNoUnusedMessages(t *testing.T) {
	literals := map[string]bool{}
	collect := func(text string) {
		for _, m := range stringLiteral.FindAllStringSubmatch(text, -1) {
			literals[m[1]] = true
		}
	}
	for _, s := range sources(t) {
		if !strings.HasSuffix(s.rel, "_gen.go") && !s.isTest() {
			collect(s.raw)
		}
	}
	err := filepath.WalkDir(filepath.Join("..", "..", "frontend", "src"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.Contains(p, ".gen.") {
			return err
		}
		raw, err := os.ReadFile(p)
		collect(string(raw))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	used := func(key string) bool {
		if literals[key] {
			return true
		}
		for i := range key {
			if (key[i] == '.' || key[i] == '_') && literals[key[:i+1]] {
				return true
			}
		}
		return false
	}
	catalogs, err := filepath.Glob(filepath.Join("..", "..", "locales", "en-US", "*.json"))
	if err != nil || len(catalogs) == 0 {
		t.Fatalf("no message catalogs: %v", err)
	}
	for _, path := range catalogs {
		if filepath.Base(path) == "macos-glossary.json" {
			continue // Apple's wording, looked up by the text it translates
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var messages map[string]json.RawMessage
		if err := json.Unmarshal(raw, &messages); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for key := range messages {
			if !strings.HasPrefix(key, "$") && !used(key) {
				t.Errorf("%s: no code shows message %q", filepath.Base(path), key)
			}
		}
	}
}
