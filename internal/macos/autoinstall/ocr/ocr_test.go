package ocr

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type stubDownloader struct {
	attempts []DownloadOptions
	fn       func(opts DownloadOptions) ([]byte, error)
}

func (s *stubDownloader) DownloadAndWait(_ context.Context, opts DownloadOptions) (string, error) {
	s.attempts = append(s.attempts, opts)
	data, err := s.fn(opts)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(opts.Dest, data, 0o644); err != nil {
		return "", err
	}
	return opts.Dest, nil
}

func TestFetchAssetWithFallbackSwitchesOnTimeoutAndBadHash(t *testing.T) {
	payload := []byte("valid-rapidocr-onnx-model-bytes")
	sum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(sum[:])

	dl := &stubDownloader{
		fn: func(opts DownloadOptions) ([]byte, error) {
			switch opts.URL {
			case "https://mirror1.example.com/model.onnx":
				return nil, errors.New("connect timeout")
			case "https://mirror2.example.com/model.onnx":
				return []byte("corrupted-bytes"), nil
			case "https://github.com/RapidAI/RapidOCR/releases/download/v1/model.onnx":
				return payload, nil
			default:
				return nil, errors.New("unexpected url")
			}
		},
	}

	destDir := t.TempDir()
	got, err := FetchAssetWithFallback(context.Background(), dl, destDir, AssetSpec{
		Name:   "model.onnx",
		SHA256: wantHex,
		Mirrors: []string{
			"https://mirror1.example.com/model.onnx",
			"https://mirror2.example.com/model.onnx",
			"https://github.com/RapidAI/RapidOCR/releases/download/v1/model.onnx",
		},
	}, "")
	if err != nil {
		t.Fatalf("FetchAssetWithFallback failed: %v", err)
	}
	if len(dl.attempts) != 3 {
		t.Fatalf("expected 3 mirror attempts, got %d", len(dl.attempts))
	}
	if dl.attempts[0].ConnectTimeoutMS != 5000 || dl.attempts[0].StallTimeoutMS != 15000 {
		t.Fatalf("expected fast failover timeouts 5000/15000, got %+v", dl.attempts[0])
	}
	if ok, _ := VerifyFileSHA256(got, wantHex); !ok {
		t.Fatalf("downloaded file failed SHA-256 verification")
	}
}

func TestImportOfflineBundleEnforcesSHA256AndZipSlip(t *testing.T) {
	makeZip := func(files map[string]string) ([]byte, string) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for name, content := range files {
			w, err := zw.Create(name)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write([]byte(content))
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(buf.Bytes())
		return buf.Bytes(), hex.EncodeToString(sum[:])
	}

	rawZip, sumHex := makeZip(map[string]string{
		"bundle/RapidOcrOnnx.dll":                    "dll",
		"bundle/onnxruntime.dll":                     "ort",
		"bundle/ch_PP-OCRv4_det_infer.onnx":          "det",
		"bundle/ch_ppocr_mobile_v2.0_cls_infer.onnx": "cls",
		"bundle/ch_PP-OCRv4_rec_infer.onnx":          "rec",
		"bundle/ppocr_keys_v1.txt":                   "a\nb\n",
	})
	zipPath := filepath.Join(t.TempDir(), "rapidocr.zip")
	if err := os.WriteFile(zipPath, rawZip, 0o644); err != nil {
		t.Fatal(err)
	}

	dataDir := t.TempDir()
	// Wrong hash rejected.
	if _, err := ImportOfflineBundle(zipPath, dataDir, "0000000000000000000000000000000000000000000000000000000000000000"); err == nil {
		t.Fatal("expected SHA-256 mismatch error")
	}
	// Correct hash installs cleanly.
	if _, err := ImportOfflineBundle(zipPath, dataDir, sumHex); err != nil {
		t.Fatalf("ImportOfflineBundle valid zip failed: %v", err)
	}
	if !IsRapidOCRInstalled(dataDir) {
		t.Fatal("IsRapidOCRInstalled returned false after valid offline import")
	}

	// Re-importing a replacement bundle WITHOUT optional onnxruntime.dll / cls model
	// must prune stale files from the previous import so manifest verification still passes.
	slimZip, slimHash := makeZip(map[string]string{
		"slim/RapidOcrOnnx.dll":           "static-dll",
		"slim/ch_PP-OCRv4_det_infer.onnx": "det2",
		"slim/ch_PP-OCRv4_rec_infer.onnx": "rec2",
		"slim/ppocr_keys_v1.txt":          "a\n",
	})
	slimPath := filepath.Join(t.TempDir(), "rapidocr-slim.zip")
	if err := os.WriteFile(slimPath, slimZip, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportOfflineBundle(slimPath, dataDir, slimHash); err != nil {
		t.Fatalf("re-import slim bundle failed: %v", err)
	}
	if !IsRapidOCRInstalled(dataDir) {
		t.Fatal("IsRapidOCRInstalled returned false after re-importing bundle without optional files")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "ocr", "onnxruntime.dll")); !os.IsNotExist(err) {
		t.Fatalf("expected stale onnxruntime.dll pruned on re-import, stat err=%v", err)
	}

	// Tampering with RapidOcrOnnx.dll after import must fail manifest verification before load.
	if err := os.WriteFile(filepath.Join(dataDir, "ocr", "RapidOcrOnnx.dll"), []byte("tampered-dll"), 0o644); err != nil {
		t.Fatal(err)
	}
	if IsRapidOCRInstalled(dataDir) {
		t.Fatal("IsRapidOCRInstalled must reject tampered RapidOcrOnnx.dll")
	}

	// Duplicate whitelisted basename across different subdirectories must be rejected.
	dupZip, dupHash := makeZip(map[string]string{
		"a/RapidOcrOnnx.dll":           "dll",
		"a/ch_PP-OCRv4_det_infer.onnx": "det",
		"a/ch_PP-OCRv4_rec_infer.onnx": "rec",
		"a/ppocr_keys_v1.txt":          "first\n",
		"b/ppocr_keys_v1.txt":          "second\n",
	})
	dupPath := filepath.Join(t.TempDir(), "dup.zip")
	if err := os.WriteFile(dupPath, dupZip, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportOfflineBundle(dupPath, t.TempDir(), dupHash); err == nil || !strings.Contains(err.Error(), "duplicate entry") {
		t.Fatalf("expected duplicate entry error, got %v", err)
	}

	// Zip-slip entry rejected.
	badZip, badHash := makeZip(map[string]string{
		"../evil.dll":                "bad",
		"RapidOcrOnnx.dll":           "dll",
		"ch_PP-OCRv4_det_infer.onnx": "det",
		"ch_PP-OCRv4_rec_infer.onnx": "rec",
		"ppocr_keys_v1.txt":          "a\n",
	})
	badPath := filepath.Join(t.TempDir(), "evil.zip")
	_ = os.WriteFile(badPath, badZip, 0o644)
	if _, err := ImportOfflineBundle(badPath, t.TempDir(), badHash); err == nil {
		t.Fatal("expected zip-slip entry to be rejected")
	}
}

func TestLanguageListSupports(t *testing.T) {
	if tag, ok := LanguageListSupports([]string{"zh-Hans-CN"}, "zh-hans"); !ok || tag != "zh-Hans-CN" {
		t.Fatalf("expected zh-Hans-CN to match zh-hans, got %q %v", tag, ok)
	}
	if tag, ok := LanguageListSupports([]string{"zh-Hans-CN"}, "en"); !ok || tag != "zh-Hans-CN" {
		t.Fatalf("expected zh-Hans-CN to also support en, got %q %v", tag, ok)
	}
	if _, ok := LanguageListSupports([]string{"en-US"}, "zh-hans"); ok {
		t.Fatal("en-US alone must not claim zh-hans support")
	}
}

func TestFetchAndImportRejectTraversalAndEmptyDataDir(t *testing.T) {
	dl := &stubDownloader{fn: func(_ DownloadOptions) ([]byte, error) { return []byte("x"), nil }}
	sum := sha256.Sum256([]byte("x"))
	sumHex := hex.EncodeToString(sum[:])

	if _, err := FetchAssetWithFallback(context.Background(), dl, t.TempDir(), AssetSpec{
		Name:    "../rules/evil.json",
		SHA256:  sumHex,
		Mirrors: []string{"https://example.com/a"},
	}, ""); err == nil {
		t.Fatal("expected path-traversal asset name to be rejected")
	}
	if _, err := ImportOfflineBundle("missing.zip", "", sumHex); err == nil {
		t.Fatal("expected empty dataDir to be rejected")
	}
}

func TestHasPinnedDefaultRapidOCRAssetsAndOpenNilInterface(t *testing.T) {
	if HasPinnedDefaultRapidOCRAssets() {
		t.Fatal("DefaultRapidOCRAssets without pinned digests/DLL must report false")
	}
	// Stage manifest-attested dummy RapidOCR files (invalid DLL) so Probe selects
	// rapidocr and NewRapidOCREngine fails; Open must return an untyped nil Engine interface.
	dataDir := t.TempDir()
	ocrDir := filepath.Join(dataDir, "ocr")
	if err := os.MkdirAll(ocrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hashes := map[string]string{}
	payload := []byte("not-a-valid-dll")
	sum := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sum[:])
	for _, name := range []string{"RapidOcrOnnx.dll", "ch_PP-OCRv4_det_infer.onnx", "ch_PP-OCRv4_rec_infer.onnx", "ppocr_keys_v1.txt"} {
		if err := os.WriteFile(filepath.Join(ocrDir, name), payload, 0o644); err != nil {
			t.Fatal(err)
		}
		hashes[name] = sumHex
	}
	if err := writeRapidOCRManifest(ocrDir, hashes); err != nil {
		t.Fatal(err)
	}
	eng, _, err := Open("en-US:0", dataDir, "rapidocr")
	if err == nil {
		_ = eng.Close()
		t.Fatal("expected Open with invalid RapidOcrOnnx.dll to fail")
	}
	if eng != nil {
		t.Fatalf("expected untyped nil Engine interface on error, got %T (%v)", eng, eng)
	}
}

type stubOCREngine struct{ name string }

func (s *stubOCREngine) Name() string                                      { return s.name }
func (s *stubOCREngine) MaxDimension() int                                 { return 2048 }
func (s *stubOCREngine) Recognize(context.Context, image.Image) (Result, error) { return Result{Backend: s.name}, nil }
func (s *stubOCREngine) Close() error                                      { return nil }

func TestOpenFallsBackToRapidOCRWhenWinOCRInitFails(t *testing.T) {
	// Stage attested RapidOCR files so Probe sees RapidOCRInstalled=true.
	dataDir := t.TempDir()
	ocrDir := filepath.Join(dataDir, "ocr")
	if err := os.MkdirAll(ocrDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hashes := map[string]string{}
	payload := []byte("stub-file")
	sum := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sum[:])
	for _, name := range []string{"RapidOcrOnnx.dll", "ch_PP-OCRv4_det_infer.onnx", "ch_PP-OCRv4_rec_infer.onnx", "ppocr_keys_v1.txt"} {
		if err := os.WriteFile(filepath.Join(ocrDir, name), payload, 0o644); err != nil {
			t.Fatal(err)
		}
		hashes[name] = sumHex
	}
	if err := writeRapidOCRManifest(ocrDir, hashes); err != nil {
		t.Fatal(err)
	}

	origWin := openWinOCREngine
	origRapid := openRapidOCREngine
	defer func() {
		openWinOCREngine = origWin
		openRapidOCREngine = origRapid
	}()
	winCalls := 0
	rapidCalls := 0
	openWinOCREngine = func(_ string) (Engine, error) {
		winCalls++
		return nil, errors.New("COM activation failed")
	}
	openRapidOCREngine = func(_ string) (Engine, error) {
		rapidCalls++
		return &stubOCREngine{name: "rapidocr"}, nil
	}

	eng, rep, err := Open("en-US:0", dataDir, "")
	if err != nil {
		t.Fatalf("expected Open to fall back to rapidocr, got err=%v", err)
	}
	if eng == nil || eng.Name() != "rapidocr" || rep.ActiveBackend != "rapidocr" {
		t.Fatalf("unexpected fallback engine/report: eng=%v rep=%+v", eng, rep)
	}
	if rapidCalls != 1 {
		t.Fatalf("expected rapidocr constructor called once, got %d (winCalls=%d)", rapidCalls, winCalls)
	}
}
