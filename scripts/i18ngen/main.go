// Command i18ngen compiles and validates the canonical JSON message catalogs
// under locales/{zh-CN,en-US}/*.json, enforcing:
//   - 100% key parity between zh-CN and en-US in every domain
//   - valid lightweight ICU AST syntax across every entry
//   - identical {var} placeholder sets between zh-CN, en-US, and optional $params
//
// Outputs:
//   - locales/catalogs.tar.gz
//   - frontend/src/i18n/keys.gen.ts
//   - frontend/src/i18n/domains/{core,vm,wizard,settings,plugins}.gen.ts
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/i18n"
)

var (
	allDomains    = []string{"core", "vm", "wizard", "settings", "plugins", "native", "macos-glossary"}
	feLazyDomains = []string{"wizard", "settings", "plugins"}
)

type parsedEntry struct {
	Message   string
	Params    []string
	Comment   string
	MaxLength int
}

func main() {
	root := "."
	if _, err := os.Stat("locales/zh-CN/core.json"); err != nil {
		fmt.Fprintf(os.Stderr, "i18ngen: must be run from repository root: %v\n", err)
		os.Exit(1)
	}

	zhByDomain := make(map[string]map[string]parsedEntry)
	enByDomain := make(map[string]map[string]parsedEntry)
	keyOwnerDomain := make(map[string]string)

	var validationErrors []string

	for _, dom := range allDomains {
		zhPath := filepath.Join(root, "locales", "zh-CN", dom+".json")
		enPath := filepath.Join(root, "locales", "en-US", dom+".json")

		zhMap, err := readCatalogFile(zhPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "i18ngen: read %s: %v\n", zhPath, err)
			os.Exit(1)
		}
		enMap, err := readCatalogFile(enPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "i18ngen: read %s: %v\n", enPath, err)
			os.Exit(1)
		}

		for k := range zhMap {
			if prevDom, exists := keyOwnerDomain[k]; exists {
				validationErrors = append(validationErrors, fmt.Sprintf("duplicate key %q across domains %q and %q", k, prevDom, dom))
			}
			keyOwnerDomain[k] = dom
			if _, ok := enMap[k]; !ok {
				validationErrors = append(validationErrors, fmt.Sprintf("[%s] key %q exists in zh-CN but missing in en-US", dom, k))
			}
		}
		for k := range enMap {
			if _, ok := zhMap[k]; !ok {
				validationErrors = append(validationErrors, fmt.Sprintf("[%s] key %q exists in en-US but missing in zh-CN", dom, k))
			}
		}

		keys := sortedKeys(zhMap)
		for _, k := range keys {
			ze, ok := zhMap[k]
			if !ok {
				continue
			}
			ee, ok := enMap[k]
			if !ok {
				continue
			}
			_, zhVars, zErr := i18n.ParseICU(ze.Message)
			if zErr != nil {
				validationErrors = append(validationErrors, fmt.Sprintf("[%s] zh-CN %q invalid ICU syntax: %v", dom, k, zErr))
				continue
			}
			_, enVars, eErr := i18n.ParseICU(ee.Message)
			if eErr != nil {
				validationErrors = append(validationErrors, fmt.Sprintf("[%s] en-US %q invalid ICU syntax: %v", dom, k, eErr))
				continue
			}
			if !reflect.DeepEqual(zhVars, enVars) {
				validationErrors = append(validationErrors, fmt.Sprintf("[%s] placeholder mismatch for %q: zh-CN=%v vs en-US=%v", dom, k, zhVars, enVars))
			}
			if len(ze.Params) > 0 {
				decl := append([]string(nil), ze.Params...)
				sort.Strings(decl)
				if !reflect.DeepEqual(decl, zhVars) {
					validationErrors = append(validationErrors, fmt.Sprintf("[%s] zh-CN $params %v does not match template vars %v for %q", dom, ze.Params, zhVars, k))
				}
			}
			if len(ee.Params) > 0 {
				decl := append([]string(nil), ee.Params...)
				sort.Strings(decl)
				if !reflect.DeepEqual(decl, enVars) {
					validationErrors = append(validationErrors, fmt.Sprintf("[%s] en-US $params %v does not match template vars %v for %q", dom, ee.Params, enVars, k))
				}
			}
		}

		zhByDomain[dom] = zhMap
		enByDomain[dom] = enMap
	}

	if len(validationErrors) > 0 {
		for _, msg := range validationErrors {
			fmt.Fprintln(os.Stderr, "ERROR:", msg)
		}
		os.Exit(1)
	}

	if err := writeCompressedLocales(root); err != nil {
		fmt.Fprintf(os.Stderr, "i18ngen: write compressed locales: %v\n", err)
		os.Exit(1)
	}
	if err := writeFrontendCatalogs(root, zhByDomain, enByDomain); err != nil {
		fmt.Fprintf(os.Stderr, "i18ngen: write frontend catalogs: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("i18ngen: OK")
}

func readCatalogFile(path string) (map[string]parsedEntry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		return nil, err
	}
	out := make(map[string]parsedEntry, len(rawMap))
	for k, v := range rawMap {
		if strings.HasPrefix(k, "$") {
			continue
		}
		var plain string
		if err := json.Unmarshal(v, &plain); err == nil {
			out[k] = parsedEntry{Message: plain}
			continue
		}
		var meta struct {
			Message   string   `json:"message"`
			Params    []string `json:"$params"`
			Comment   string   `json:"$comment"`
			MaxLength int      `json:"$maxLength"`
		}
		if err := json.Unmarshal(v, &meta); err != nil {
			return nil, fmt.Errorf("key %q: %w", k, err)
		}
		out[k] = parsedEntry{
			Message:   meta.Message,
			Params:    meta.Params,
			Comment:   meta.Comment,
			MaxLength: meta.MaxLength,
		}
	}
	return out, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func writeCompressedLocales(root string) error {
	var names []string
	for _, loc := range []string{"en-US", "zh-CN"} {
		for _, dom := range allDomains {
			names = append(names, loc+"/"+dom+".json")
		}
	}
	sort.Strings(names)

	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return err
	}
	gz.ModTime = time.Unix(0, 0).UTC()
	tw := tar.NewWriter(gz)
	for _, rel := range names {
		raw, err := os.ReadFile(filepath.Join(root, "locales", filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{
			Name:    rel,
			Mode:    0o644,
			Size:    int64(len(raw)),
			ModTime: time.Unix(0, 0).UTC(),
		}); err != nil {
			return err
		}
		if _, err := tw.Write(raw); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(root, "locales", "catalogs.tar.gz"), buf.Bytes(), 0o644)
}

func writeFrontendCatalogs(root string, zhByDom, enByDom map[string]map[string]parsedEntry) error {
	feDir := filepath.Join(root, "frontend/src/i18n")
	domDir := filepath.Join(feDir, "domains")
	if err := os.MkdirAll(domDir, 0o755); err != nil {
		return err
	}

	// Merge macos-glossary into frontend core domain as well so UI components can use official glossary keys.
	feDomains := []string{"core", "vm", "wizard", "settings", "plugins"}
	var allFEKeys []string

	for _, dom := range feDomains {
		zhMap := make(map[string]string)
		enMap := make(map[string]string)
		for k, v := range zhByDom[dom] {
			zhMap[k] = v.Message
		}
		for k, v := range enByDom[dom] {
			enMap[k] = v.Message
		}
		if dom == "core" {
			for k, v := range zhByDom["macos-glossary"] {
				zhMap[k] = v.Message
			}
			for k, v := range enByDom["macos-glossary"] {
				enMap[k] = v.Message
			}
		}

		keys := sortedKeys(zhMap)
		allFEKeys = append(allFEKeys, keys...)

		isLazy := false
		for _, ld := range feLazyDomains {
			if ld == dom {
				isLazy = true
				break
			}
		}

		var b bytes.Buffer
		b.WriteString("// Code generated by scripts/i18ngen; DO NOT EDIT.\n")
		if isLazy {
			b.WriteString("import { registerBuiltinDomain } from '../runtime'\n\n")
		} else {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "export const %sZh: Record<string, string> = {\n", dom)
		for _, k := range keys {
			fmt.Fprintf(&b, "  %s: %s,\n", tsQuoted(k), tsQuoted(zhMap[k]))
		}
		b.WriteString("}\n\n")
		fmt.Fprintf(&b, "export const %sEn: Record<string, string> = {\n", dom)
		for _, k := range keys {
			fmt.Fprintf(&b, "  %s: %s,\n", tsQuoted(k), tsQuoted(enMap[k]))
		}
		b.WriteString("}\n")
		if isLazy {
			fmt.Fprintf(&b, "\nregisterBuiltinDomain(%sZh, %sEn)\n", dom, dom)
		}

		if err := os.WriteFile(filepath.Join(domDir, dom+".gen.ts"), b.Bytes(), 0o644); err != nil {
			return err
		}
	}

	sort.Strings(allFEKeys)
	var kb bytes.Buffer
	kb.WriteString("// Code generated by scripts/i18ngen; DO NOT EDIT.\n\n")
	kb.WriteString("export type I18nKey =\n")
	for i, k := range allFEKeys {
		sep := ""
		if i == len(allFEKeys)-1 {
			sep = ";"
		}
		fmt.Fprintf(&kb, "  | %s%s\n", tsQuoted(k), sep)
	}
	return os.WriteFile(filepath.Join(feDir, "keys.gen.ts"), kb.Bytes(), 0o644)
}

func tsQuoted(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}
