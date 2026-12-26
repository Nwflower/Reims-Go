package ocr

import (
	"context"
	"image"
	goruntime "runtime"
	"strings"
)

// Word is one recognized word/token with its pixel bounding box relative to
// the input image passed to Recognize.
type Word struct {
	Text string          `json:"text"`
	Rect image.Rectangle `json:"rect"`
}

// Line is one recognized text line containing its constituent words.
type Line struct {
	Text  string          `json:"text"`
	Rect  image.Rectangle `json:"rect"`
	Words []Word          `json:"words,omitempty"`
}

// Result is the structured OCR output for one image or cropped ROI.
type Result struct {
	Backend string `json:"backend"`
	Text    string `json:"text"`
	Lines   []Line `json:"lines"`
}

// ProbeReport summarizes local OCR backend availability for a target guest language.
type ProbeReport struct {
	GuestLang             string   `json:"guest_lang"`
	RequiredLanguage      string   `json:"required_language"`
	WinOCRAvailable       bool     `json:"winocr_available"`
	WinOCRLanguages       []string `json:"winocr_languages,omitempty"`
	WinOCRMaxDimension    int      `json:"winocr_max_dimension,omitempty"`
	WinOCRSupportsTarget  bool     `json:"winocr_supports_target"`
	RapidOCRInstalled     bool     `json:"rapidocr_installed"`
	ActiveBackend         string   `json:"active_backend"` // "winocr" | "rapidocr" | "missing"
	NeedsRapidOCRDownload bool     `json:"needs_rapidocr_download"`
	NeedsRapidOCRImport   bool     `json:"needs_rapidocr_import,omitempty"`
}

// Engine defines the unified pure-local OCR backend interface.
type Engine interface {
	Name() string
	MaxDimension() int
	Recognize(ctx context.Context, img image.Image) (Result, error)
	Close() error
}

// RequiredLangPrefix maps a macOS GuestLang string (such as "zh-Hans:0",
// "zh-Hant:0", "ja:0", "en-US:0") to its primary BCP-47 language prefix.
func RequiredLangPrefix(guestLang string) string {
	raw := strings.TrimSpace(guestLang)
	if idx := strings.IndexByte(raw, ':'); idx >= 0 {
		raw = raw[:idx]
	}
	low := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case strings.HasPrefix(low, "zh-hant"), strings.HasPrefix(low, "zh-tw"), strings.HasPrefix(low, "zh-hk"):
		return "zh-hant"
	case strings.HasPrefix(low, "zh"):
		return "zh-hans"
	case strings.HasPrefix(low, "ja"):
		return "ja"
	case strings.HasPrefix(low, "ko"):
		return "ko"
	default:
		return "en"
	}
}

// LanguageListSupports checks whether any installed Windows.Media.Ocr language
// tag can recognize targetPrefix. Per real Windows 11 measurements,
// zh-Hans/zh-Hant/ja/ko OCR packs also recognize Latin/English text cleanly.
func LanguageListSupports(available []string, targetPrefix string) (string, bool) {
	target := strings.ToLower(strings.TrimSpace(targetPrefix))
	if target == "" {
		target = "en"
	}
	for _, tag := range available {
		low := strings.ToLower(strings.TrimSpace(tag))
		if low == target || strings.HasPrefix(low, target+"-") {
			return tag, true
		}
		if target == "zh-hans" && (strings.HasPrefix(low, "zh-cn") || strings.HasPrefix(low, "zh-sg")) {
			return tag, true
		}
		if target == "zh-hant" && (strings.HasPrefix(low, "zh-tw") || strings.HasPrefix(low, "zh-hk") || strings.HasPrefix(low, "zh-mo")) {
			return tag, true
		}
	}
	// Any installed CJK Windows OCR pack reliably recognizes ASCII/English UI labels.
	if target == "en" && len(available) > 0 {
		return available[0], true
	}
	return "", false
}

// Probe inspects Windows.Media.Ocr availability for guestLang.
// Any preferredBackend (including legacy "rapidocr") resolves to Windows OCR.
func Probe(guestLang, dataDir, preferredBackend string) ProbeReport {
	if goruntime.GOOS == "linux" {
		return probeTesseract(guestLang, preferredBackend)
	}
	req := RequiredLangPrefix(guestLang)
	langs, maxDim, winErr := ListWinOCRLanguages()
	winOK := winErr == nil && len(langs) > 0
	_, winSupports := LanguageListSupports(langs, req)

	rep := ProbeReport{
		GuestLang:            guestLang,
		RequiredLanguage:     req,
		WinOCRAvailable:      winOK,
		WinOCRLanguages:      langs,
		WinOCRMaxDimension:   maxDim,
		WinOCRSupportsTarget: winOK && winSupports,
	}
	if rep.WinOCRSupportsTarget {
		rep.ActiveBackend = "winocr"
	} else {
		rep.ActiveBackend = "missing"
	}
	return rep
}

var openWinOCREngine = func(tag string) (Engine, error) {
	eng, err := NewWinOCREngine(tag)
	if err != nil {
		return nil, err
	}
	return eng, nil
}

// Open selects and initializes Windows.Media.Ocr for guestLang.
func Open(guestLang, dataDir, preferredBackend string) (Engine, ProbeReport, error) {
	if goruntime.GOOS == "linux" {
		rep := probeTesseract(guestLang, preferredBackend)
		if rep.ActiveBackend != "tesseract" {
			return nil, rep, ErrLanguagePackMissing{Required: rep.RequiredLanguage, Available: rep.WinOCRLanguages}
		}
		eng, err := openTesseractEngine(guestLang)
		return eng, rep, err
	}
	rep := Probe(guestLang, dataDir, preferredBackend)
	if rep.ActiveBackend != "winocr" {
		return nil, rep, ErrLanguagePackMissing{Required: rep.RequiredLanguage, Available: rep.WinOCRLanguages}
	}
	tag, _ := LanguageListSupports(rep.WinOCRLanguages, rep.RequiredLanguage)
	eng, err := openWinOCREngine(tag)
	if err != nil {
		return nil, rep, err
	}
	return eng, rep, nil
}

// ErrLanguagePackMissing indicates that neither Windows.Media.Ocr nor a local
// RapidOCR bundle can recognize Required yet.
type ErrLanguagePackMissing struct {
	Required  string
	Available []string
}

func (e ErrLanguagePackMissing) Error() string {
	return "local OCR language pack missing for " + e.Required + " (install the Windows OCR language pack for this language)"
}
