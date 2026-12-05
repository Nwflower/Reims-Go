package rules

import (
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
)

//go:embed data/*.json
var builtinFS embed.FS

// RulePack is a pure declarative JSON rule collection (no executable scripts).
type RulePack struct {
	Version int    `json:"version"`
	Rules   []Rule `json:"rules"`
}

// Rule describes one page/modal recognition rule and its safe declarative actions.
type Rule struct {
	ID            string   `json:"id"`
	Stage         string   `json:"stage"` // "recovery" | "setup_assistant" | "desktop"
	Priority      int      `json:"priority"`
	RequiresSLA   bool     `json:"requires_sla,omitempty"`
	AllowHighRisk bool     `json:"allow_high_risk,omitempty"`
	Match         Match    `json:"match"`
	Actions       []Action `json:"actions"`
	Verify        Verify   `json:"verify,omitempty"`
}

type Match struct {
	ROI   string   `json:"roi"`
	AnyOf []string `json:"any_of"`
	AllOf []string `json:"all_of,omitempty"`
	Fuzzy bool     `json:"fuzzy,omitempty"`
}

type Action struct {
	Op          string   `json:"op"` // click_ocr | click_blue_button | key | ensure_checkbox | fill_account_form | select_pref_ocr | click_circle_or_key | pause_for_user
	ROI         string   `json:"roi,omitempty"`
	AnyOf       []string `json:"any_of,omitempty"`
	Fuzzy       bool     `json:"fuzzy,omitempty"`
	Key         string   `json:"key,omitempty"`
	Modifiers   []string `json:"modifiers,omitempty"`
	WantChecked *bool    `json:"want_checked,omitempty"`
	PrefKey     string   `json:"pref_key,omitempty"`
	FallbackKey string   `json:"fallback_key,omitempty"`
	PauseReason string   `json:"pause_reason,omitempty"`
}

type Verify struct {
	WaitChangeMS int `json:"wait_change_ms,omitempty"`
	MaxRetries   int `json:"max_retries,omitempty"`
}

var allowedOps = map[string]bool{
	"click_ocr":           true,
	"click_blue_button":   true,
	"key":                 true,
	"ensure_checkbox":     true,
	"fill_account_form":   true,
	"select_pref_ocr":     true,
	"click_circle_or_key": true,
	"pause_for_user":      true,
}

var allowedStages = map[string]bool{
	"recovery":        true,
	"setup_assistant": true,
	"desktop":         true,
}

// HighRiskKeywords trigger an immediate safety pause if present on screen and
// not explicitly handled by an AllowHighRisk rule.
var HighRiskKeywords = []string{
	"erase", "抹掉", "抹除",
	"recovery key", "恢复密钥", "復原密鑰",
	"two-factor", "双重认证", "雙重認證",
	"refusing to erase", "multiple eligible disks", "multiple candidate disks", "already has partitions", "[y/n]", "no writable target", "offline installer package not found",
	"an error occurred", "发生错误", "安装失败", "installation failed",
	"mac data will not be securely encrypted",
}

// TerminalHighRiskKeywords catches real abort, error, or interactive non-blank
// disk prompts from REIMSHELP/install.sh without falsely matching normal blank
// VM disk formatting ("Started erase on disk0" / "Finished erase on disk0").
var TerminalHighRiskKeywords = []string{
	"refusing to erase",
	"already has partitions",
	"all data on it will be lost",
	"multiple eligible disks",
	"multiple candidate disks",
	"[y/n]",
	"no writable target",
	"offline installer package not found",
	"install macos app not found",
	"command not found",
	"no such file or directory",
	"aborted",
	"an error occurred",
	"installation failed",
	"发生错误",
	"安装失败",
}

// Engine holds validated, priority-sorted declarative rules.
type Engine struct {
	rules []Rule
}

// LoadEngine loads embedded built-in rule packs and overlays any user JSON
// rule patches found under <dataDir>/rules/*.json.
func LoadEngine(dataDir string) (*Engine, error) {
	byID := map[string]Rule{}

	entries, err := builtinFS.ReadDir("data")
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := builtinFS.ReadFile("data/" + e.Name())
		if err != nil {
			return nil, err
		}
		if err := mergePack(byID, raw, e.Name()); err != nil {
			return nil, err
		}
	}

	if strings.TrimSpace(dataDir) != "" {
		userDir := filepath.Join(dataDir, "rules")
		if userEntries, err := os.ReadDir(userDir); err == nil {
			for _, e := range userEntries {
				if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
					continue
				}
				raw, err := os.ReadFile(filepath.Join(userDir, e.Name()))
				if err != nil {
					return nil, err
				}
				if err := mergePack(byID, raw, e.Name()); err != nil {
					return nil, err
				}
			}
		}
	}

	list := make([]Rule, 0, len(byID))
	for _, r := range byID {
		list = append(list, r)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Priority != list[j].Priority {
			return list[i].Priority > list[j].Priority
		}
		return list[i].ID < list[j].ID
	})
	return &Engine{rules: list}, nil
}

func mergePack(byID map[string]Rule, raw []byte, source string) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	var pack RulePack
	if err := dec.Decode(&pack); err != nil {
		return fmt.Errorf("parse rule pack %s: %w", source, err)
	}
	for _, r := range pack.Rules {
		if err := validateRule(r); err != nil {
			return fmt.Errorf("rule %q in %s: %w", r.ID, source, err)
		}
		byID[r.ID] = r
	}
	return nil
}

func validateRule(r Rule) error {
	if strings.TrimSpace(r.ID) == "" {
		return fmt.Errorf("empty rule id")
	}
	if !allowedStages[r.Stage] {
		return fmt.Errorf("unsupported stage %q", r.Stage)
	}
	if len(r.Match.AnyOf) == 0 && len(r.Match.AllOf) == 0 {
		return fmt.Errorf("match must specify any_of or all_of")
	}
	if len(r.Actions) == 0 {
		return fmt.Errorf("rule must declare at least one action")
	}
	for _, act := range r.Actions {
		if !allowedOps[act.Op] {
			return fmt.Errorf("unsupported action op %q", act.Op)
		}
	}
	return nil
}

// RulesForStage returns priority-ordered rules for stage.
func (e *Engine) RulesForStage(stage string) []Rule {
	var out []Rule
	for _, r := range e.rules {
		if r.Stage == stage {
			out = append(out, r)
		}
	}
	return out
}

// MatchScreen evaluates all rules for stage against ROI text maps (roiName -> full text).
func (e *Engine) MatchScreen(stage string, roiTexts map[string]string) (Rule, bool) {
	for _, r := range e.rules {
		if r.Stage != stage {
			continue
		}
		text := roiTexts[r.Match.ROI]
		if !hasMeaningfulOCRText(text) {
			text = roiTexts["full"]
		}
		if matchesRuleText(r.Match, text) {
			return r, true
		}
	}
	return Rule{}, false
}

func hasMeaningfulOCRText(s string) bool {
	letters := 0
	for _, r := range NormalizeText(s) {
		if unicode.IsLetter(r) {
			letters++
			if letters >= 2 {
				return true
			}
		}
	}
	return false
}

func matchesRuleText(m Match, text string) bool {
	if len(m.AnyOf) > 0 {
		ok := false
		for _, phrase := range m.AnyOf {
			if MatchPhrase(text, phrase, m.Fuzzy) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	for _, phrase := range m.AllOf {
		if !MatchPhrase(text, phrase, m.Fuzzy) {
			return false
		}
	}
	return true
}

// DetectHighRiskKeyword returns the first matching high-risk keyword in text.
// Besides exact unnegated matching, it applies guarded fuzzy tolerance for
// single-character OCR noise (full fuzzy for long phrases >= 8 compact runes,
// and whole-word Levenshtein <= 1 for 5+ char ASCII words like "erase" so
// benign words like "please" or "ease" never false-positive).
func DetectHighRiskKeyword(text string) (string, bool) {
	for _, kw := range HighRiskKeywords {
		if matchHighRiskKeyword(text, kw) {
			return kw, true
		}
	}
	return "", false
}

// DetectTerminalHighRiskKeyword checks Recovery Terminal output for real
// non-blank disk prompts or script errors while allowing normal blank-disk
// diskutil erase output.
func DetectTerminalHighRiskKeyword(text string) (string, bool) {
	for _, kw := range TerminalHighRiskKeywords {
		if matchHighRiskKeyword(text, kw) {
			return kw, true
		}
	}
	return "", false
}

func matchHighRiskKeyword(text, kw string) bool {
	if MatchPhrase(text, kw, false) {
		return true
	}
	nc := CompactText(kw)
	nr := []rune(nc)
	if len(nr) >= 8 {
		return MatchPhrase(text, kw, true)
	}
	// Whole-word fuzzy check for single ASCII high-risk words (e.g. "erase" vs OCR "erasc").
	if len(nr) >= 5 && isPureASCIIWord(nc) {
		return matchASCIIWordFuzzy(text, nr)
	}
	return false
}

func isPureASCIIWord(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isASCIILetter(s[i]) {
			return false
		}
	}
	return true
}

func matchASCIIWordFuzzy(text string, needle []rune) bool {
	norm := NormalizeText(text)
	if norm == "" {
		return false
	}
	tokens := strings.FieldsFunc(norm, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\''
	})
	for i, tok := range tokens {
		if len(tok) < len(needle) || !isPureASCIIWord(tok) {
			continue
		}
		if i > 0 && isPrecededByNegation(tokens[i-1]) {
			continue
		}
		if levenshtein([]rune(tok), needle) <= 1 {
			return true
		}
	}
	return false
}
