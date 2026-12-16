//go:build linux

package ocr

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"os/exec"
	"strconv"
	"strings"
)

const tesseractMaxDimension = 4096

type tesseractEngine struct {
	lang string
}

func tesseractLanguages(prefix string) string {
	switch strings.ToLower(strings.TrimSpace(prefix)) {
	case "zh-hans":
		return "chi_sim+eng"
	case "zh-hant":
		return "chi_tra+eng"
	case "ja":
		return "jpn+eng"
	case "ko":
		return "kor+eng"
	default:
		return "eng"
	}
}

func tesseractListLanguages() []string {
	out, err := exec.Command("tesseract", "--list-langs").CombinedOutput()
	if err != nil {
		return nil
	}
	var langs []string
	for i, line := range strings.Split(string(out), "\n") {
		if i == 0 {
			continue
		}
		if tag := strings.TrimSpace(line); tag != "" {
			langs = append(langs, tag)
		}
	}
	return langs
}

func tesseractHasLanguages(required string) bool {
	available := tesseractListLanguages()
	if len(available) == 0 {
		return false
	}
	for _, want := range strings.Split(required, "+") {
		found := false
		for _, have := range available {
			if strings.EqualFold(strings.TrimSpace(have), want) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// probeTesseract replaces the Windows OCR probes on Linux.
func probeTesseract(guestLang, preferredBackend string) ProbeReport {
	req := RequiredLangPrefix(guestLang)
	langs := tesseractListLanguages()
	lang := tesseractLanguages(req)
	ok := tesseractHasLanguages(lang)
	rep := ProbeReport{
		GuestLang:            guestLang,
		RequiredLanguage:     req,
		WinOCRAvailable:      false,
		WinOCRLanguages:      langs,
		WinOCRMaxDimension:   tesseractMaxDimension,
		WinOCRSupportsTarget: ok,
		ActiveBackend:        "missing",
	}
	pref := strings.ToLower(strings.TrimSpace(preferredBackend))
	switch {
	case pref == "rapidocr":
		rep.ActiveBackend = "missing"
	case ok && (pref == "tesseract" || pref == "auto" || pref == "" || pref == "winocr"):
		rep.ActiveBackend = "tesseract"
	}
	if rep.ActiveBackend == "missing" {
		rep.NeedsRapidOCRImport = true
	}
	return rep
}

// openTesseractEngine initializes the local Tesseract CLI backend.
func openTesseractEngine(guestLang string) (Engine, error) {
	lang := tesseractLanguages(RequiredLangPrefix(guestLang))
	if !tesseractHasLanguages(lang) {
		return nil, fmt.Errorf("tesseract language pack %s is not installed", lang)
	}
	return &tesseractEngine{lang: lang}, nil
}

func (e *tesseractEngine) Name() string        { return "tesseract" }
func (e *tesseractEngine) MaxDimension() int   { return tesseractMaxDimension }
func (e *tesseractEngine) Close() error        { return nil }

func (e *tesseractEngine) Recognize(ctx context.Context, img image.Image) (Result, error) {
	if img == nil {
		return Result{Backend: e.Name()}, nil
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		return Result{}, err
	}
	cmd := exec.CommandContext(ctx, "tesseract", "stdin", "stdout", "-l", e.lang, "--psm", "6", "tsv")
	cmd.Stdin = &pngBuf
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return Result{}, fmt.Errorf("tesseract: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return parseTesseractTSV(stdout.String(), e.Name()), nil
}

func parseTesseractTSV(text, backend string) Result {
	result := Result{Backend: backend}
	lines := make(map[int]*Line)
	var order []int
	for _, row := range strings.Split(text, "\n") {
		fields := strings.Split(row, "\t")
		if len(fields) < 12 {
			continue
		}
		wordText := strings.TrimSpace(fields[11])
		if wordText == "" || fields[0] == "level" {
			continue
		}
		conf, err := strconv.ParseFloat(fields[10], 64)
		if err == nil && conf < 25 {
			continue
		}
		left, _ := strconv.Atoi(fields[6])
		top, _ := strconv.Atoi(fields[7])
		width, _ := strconv.Atoi(fields[8])
		height, _ := strconv.Atoi(fields[9])
		lineNo, _ := strconv.Atoi(fields[4])
		rect := image.Rect(left, top, left+width, top+height)
		word := Word{Text: wordText, Rect: rect}
		line, ok := lines[lineNo]
		if !ok {
			line = &Line{}
			lines[lineNo] = line
			order = append(order, lineNo)
		}
		if line.Text == "" {
			line.Text = wordText
		} else {
			line.Text += " " + wordText
		}
		line.Words = append(line.Words, word)
		line.Rect = line.Rect.Union(rect)
		result.Text += wordText + " "
	}
	for _, no := range order {
		result.Lines = append(result.Lines, *lines[no])
	}
	result.Text = strings.TrimSpace(result.Text)
	return result
}
