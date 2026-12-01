package goldengate

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDefaultManifest(t *testing.T) {
	manifest := DefaultManifest()
	if manifest.Build != "26B131" || manifest.DonorBuild != "25G342" || manifest.MacOSVersion != "27.2.1" ||
		MinTargetDiskGiB != 80 || MinBuildFreeGiB != 120 {
		t.Fatalf("unexpected release defaults: %+v", manifest)
	}
	seen := make(map[string]bool)
	for _, assets := range [][]UpstreamAsset{manifest.Assets, manifest.SystemAssets} {
		for _, asset := range assets {
			u, err := url.Parse(asset.URL)
			if err != nil || u.Scheme != "https" || u.Host == "" || asset.Name == "" || asset.Version == "" || asset.Purpose == "" {
				t.Errorf("incomplete asset: %+v", asset)
			}
			if digest, err := hex.DecodeString(asset.SHA256); asset.SHA256 != "" && (err != nil || len(digest) != sha256.Size) {
				t.Errorf("invalid SHA-256 for %s: %q", asset.ID, asset.SHA256)
			}
			if seen[asset.ID] {
				t.Errorf("duplicated asset %s", asset.ID)
			}
			seen[asset.ID] = true
		}
	}
	for _, asset := range manifest.Assets {
		if asset.ID == "hao-patcher" {
			if asset.License != "MIT (contains BSD-4-Clause OCLP integration & wxWindows 3.1 frida-gum)" || asset.SHA256 == "" {
				t.Errorf("incorrect patcher asset: %+v", asset)
			}
			continue
		}
		if asset.ID == "hao-runtime" && (asset.Version != "v0.0.1-beta.1 (497f12609b76)" ||
			!strings.Contains(asset.URL, "/v0.0.1-beta.1/") || asset.SHA256 != "d5b3f8dddb30cb289810624240411ae6d6a28448ed3597404fb92edfaacfbdc2") {
			t.Errorf("incorrect runtime asset: %+v", asset)
		}
		if asset.License != "MIT" && asset.License != "BSD-3-Clause" {
			t.Errorf("unexpected source license for %s: %s", asset.ID, asset.License)
		}
	}
	for _, asset := range manifest.SystemAssets {
		switch asset.ID {
		case "kdk":
			if asset.URL != "https://developer.apple.com/download/all/?q=25G342" {
				t.Errorf("incorrect KDK download page: %s", asset.URL)
			}
		case "tahoe-installer":
			if asset.Name != "InstallAssistant.pkg" || asset.Version != "25G342" || asset.SHA256 != "3d9551b7a18c1fa2f86e7002a132ec3db34d7915fa842cb1e890480b51be4ef3" {
				t.Errorf("incorrect Tahoe installer asset: %+v", asset)
			}
		}
	}
	for _, id := range []string{"hao-patcher", "hao-runtime", "opencore", "lilu", "cryptexfixup", "virtualsmc", "hfsplus", "ipsw", "restore-ipsw", "kdk", "tahoe-installer"} {
		if !seen[id] {
			t.Errorf("missing asset %s", id)
		}
	}
}

const plistHeader = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
`

func makeIPSW(t *testing.T, plistName, version, build string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.ipsw")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	archive := zip.NewWriter(file)
	entry, err := archive.Create(plistName)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintf(entry, "%s<plist><dict><key>ProductBuildVersion</key><string>%s</string>"+
		"<key>Other</key><dict><key>ProductVersion</key><string>nested</string></dict>"+
		"<key>ProductVersion</key><string>%s</string></dict></plist>", plistHeader, build, version)
	if err := errors.Join(err, archive.Close(), file.Close()); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestInspectIPSW(t *testing.T) {
	for _, tc := range []struct {
		name, plist, version, build string
		supported, wantErr          bool
	}{
		{"restore", "Restore.plist", "27.2.1", "26B131", true, false},
		{"manifest fallback", "BuildManifest.plist", "27.3", "26B131", true, false},
		{"wrong version", "Restore.plist", "26.7.3", "26B131", false, false},
		{"wrong build", "Restore.plist", "27.2.1", "26B132", false, false},
		{"missing plist", "Info.plist", "27.2.1", "26B131", false, true},
		{"corrupt archive", "", "", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var path string
			if tc.plist == "" {
				path = filepath.Join(t.TempDir(), "broken.ipsw")
				putTestFile(t, path, "not a zip")
			} else {
				path = makeIPSW(t, tc.plist, tc.version, tc.build)
			}
			info, err := InspectIPSW(path)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected inspection error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if info.Path != path || info.SizeBytes <= 0 || info.ProductVersion != tc.version ||
				info.ProductBuild != tc.build || info.Supported != tc.supported || (info.Reason == "") != tc.supported {
				t.Fatalf("unexpected inspection: %+v", info)
			}
		})
	}
}

func TestDownloadFile(t *testing.T) {
	const payload = "0123456789abcdef"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(payload)))
	for _, tc := range []struct {
		name, part, wantRange string
		ignoreRange, badRange bool
		wrongHash, cancel     bool
		corruptComplete       bool
	}{
		{name: "resume", part: payload[:5], wantRange: "bytes=5-"},
		{name: "missing parent"},
		{name: "already complete", part: payload, wantRange: "bytes=16-"},
		{name: "server ignores range", part: payload[:5], wantRange: "bytes=5-", ignoreRange: true},
		{name: "wrong content range", part: payload[:5], wantRange: "bytes=5-", badRange: true},
		{name: "wrong checksum", wrongHash: true},
		{name: "retry a corrupt complete part", part: "0123456789abcdeg", wantRange: "bytes=16-", corruptComplete: true},
		{name: "cancelled", part: payload[:5], wantRange: "bytes=5-", cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				wantRange := tc.wantRange
				if tc.corruptComplete && r.Header.Get("Range") == "" {
					wantRange = ""
				}
				if r.Header.Get("User-Agent") != "Reims-Go/GoldenGate" || r.Header.Get("Range") != wantRange {
					t.Error("incorrect download headers", r.Header)
				}
				if tc.badRange {
					w.Header().Set("Content-Range", "bytes 3-15/16")
					w.WriteHeader(http.StatusPartialContent)
					return
				}
				if tc.ignoreRange {
					_, _ = io.WriteString(w, payload)
					return
				}
				http.ServeContent(w, r, "image.ipsw", time.Time{}, strings.NewReader(payload))
			}))
			defer server.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			path := filepath.Join(t.TempDir(), "new", "parent", "download.ipsw")
			if tc.part != "" {
				putTestFile(t, path+".part", tc.part)
			}
			want := digest
			if tc.wrongHash {
				want = strings.Repeat("0", 64)
			}
			var updates [][2]int64
			err := DownloadFile(ctx, server.Client(), server.URL, path, want, func(written, total int64) {
				updates = append(updates, [2]int64{written, total})
				if tc.cancel {
					cancel()
				}
			})
			if tc.wrongHash || tc.corruptComplete || tc.badRange || tc.cancel {
				mismatch := tc.wrongHash || tc.corruptComplete
				if err == nil || (tc.cancel && !errors.Is(err, context.Canceled)) ||
					(mismatch && !strings.Contains(err.Error(), "SHA-256 mismatch")) {
					t.Fatalf("unexpected error: %v", err)
				}
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("published incomplete download: %v", err)
				}
				_, err = os.Stat(path + ".part")
				if mismatch && !errors.Is(err, os.ErrNotExist) || !mismatch && err != nil {
					t.Fatalf("unexpected part file state: %v", err)
				}
				if tc.corruptComplete {
					if err := DownloadFile(ctx, server.Client(), server.URL, path, digest, nil); err != nil {
						t.Fatal(err)
					}
					if got := readTestFile(t, path); got != payload {
						t.Fatalf("retried content: got %q, want %q", got, payload)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := readTestFile(t, path); got != payload {
				t.Fatalf("got %q, want %q", got, payload)
			}
			firstOffset := int64(len(tc.part))
			if tc.ignoreRange {
				firstOffset = 0
			}
			if len(updates) == 0 || updates[0] != [2]int64{firstOffset, 16} || updates[len(updates)-1] != [2]int64{16, 16} {
				t.Fatalf("unexpected progress: %v", updates)
			}
			if _, err := os.Stat(path + ".part"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("download left a part file: %v", err)
			}
		})
	}
}

func TestLoopbackBridge(t *testing.T) {
	if _, err := StartLoopbackBridge(BridgeOptions{}); err == nil {
		t.Fatal("accepted an empty EFI destination")
	}
	dir := t.TempDir()
	source, dest := filepath.Join(dir, "asset"), filepath.Join(dir, "EFI.tar.gz")
	putTestFile(t, source, "abcdef")
	progress := make(chan ProgressEvent, 1)
	bridge, err := StartLoopbackBridge(BridgeOptions{
		Files: map[string]string{"source": source}, FilesBySHA256: map[string]string{"digest": source}, EFIDestPath: dest,
		OnProgress: func(event ProgressEvent) { progress <- event },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := bridge.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	host, port, err := net.SplitHostPort(bridge.Addr)
	if err != nil || host != "127.0.0.1" || bridge.GuestURL() != "http://10.0.2.2:"+port {
		t.Fatalf("invalid bridge address %q %q: %v", bridge.Addr, bridge.GuestURL(), err)
	}
	if token, err := hex.DecodeString(bridge.Token); err != nil || len(token) != 32 {
		t.Fatalf("invalid bridge token length or encoding")
	}
	request := func(method, path, token string, body io.Reader, headers map[string]string, length int64) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, bridge.URL()+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if length > 0 {
			req.ContentLength = length
		}
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		if err := errors.Join(err, resp.Body.Close()); err != nil {
			t.Fatal(err)
		}
		return resp, string(data)
	}
	for _, token := range []string{"", "wrong"} {
		resp, _ := request(http.MethodGet, "/files/source", token, nil, nil, 0)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("got status %d without valid token", resp.StatusCode)
		}
	}
	resp, body := request(http.MethodGet, "/files/source", bridge.Token, nil, map[string]string{"Range": "bytes=1-3"}, 0)
	if resp.StatusCode != http.StatusPartialContent || resp.Header.Get("Content-Range") != "bytes 1-3/6" || body != "bcd" {
		t.Fatalf("range returned %s %q %q", resp.Status, resp.Header.Get("Content-Range"), body)
	}
	resp, body = request(http.MethodGet, "/"+bridge.Token+"/sha256/digest", "", nil, map[string]string{"Range": "bytes=1-3"}, 0)
	if resp.StatusCode != http.StatusPartialContent || body != "bcd" {
		t.Fatalf("mirror range returned %s %q", resp.Status, body)
	}
	resp, _ = request(http.MethodGet, "/wrong/sha256/digest", "", nil, nil, 0)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("mirror with a wrong token returned %s", resp.Status)
	}
	resp, body = request(http.MethodHead, "/files/source", bridge.Token, nil, nil, 0)
	if resp.StatusCode != http.StatusOK || resp.ContentLength != 6 || body != "" {
		t.Fatalf("HEAD returned %s length %d body %q", resp.Status, resp.ContentLength, body)
	}
	resp, _ = request(http.MethodPost, "/progress", bridge.Token, strings.NewReader("{"), nil, 0)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed progress returned %s", resp.Status)
	}
	for _, body := range []io.Reader{
		strings.NewReader(`{"message":"` + strings.Repeat("x", 64<<10) + `"}`),
		strings.NewReader(`{}` + strings.Repeat(" ", 64<<10)),
	} {
		resp, _ := request(http.MethodPost, "/progress", bridge.Token, body, nil, 0)
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversize progress returned %s", resp.Status)
		}
	}
	resp, _ = request(http.MethodPost, "/progress", bridge.Token, strings.NewReader(`{"step":"assemble","percent":30,"message":"working"}`), nil, 0)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("progress returned %s", resp.Status)
	}
	select {
	case got := <-progress:
		if got != (ProgressEvent{StepAssemble, 30, "working"}) {
			t.Fatalf("unexpected progress %+v", got)
		}
	default:
		t.Fatal("missing progress callback")
	}
	resp, _ = request(http.MethodPost, "/upload-efi", bridge.Token, strings.NewReader("large"),
		map[string]string{"Expect": "100-continue"}, maxEFIUploadBytes+1)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize upload returned %s", resp.Status)
	}
	select {
	case <-bridge.Uploaded:
		t.Fatal("oversize upload signalled completion")
	default:
	}
	if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oversize upload wrote file: %v", err)
	}
	resp, _ = request(http.MethodPost, "/upload-efi", bridge.Token, strings.NewReader("efi payload"), nil, 0)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("upload returned %s", resp.Status)
	}
	select {
	case <-bridge.Uploaded:
	default:
		t.Fatal("upload did not signal completion")
	}
	if got := readTestFile(t, dest); got != "efi payload" {
		t.Fatalf("unexpected upload: %q", got)
	}
	resp, _ = request(http.MethodPost, "/upload-efi", bridge.Token, strings.NewReader("second"), nil, 0)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("second upload returned %s", resp.Status)
	}
	if err := bridge.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if conn, err := net.Dial("tcp4", bridge.Addr); err == nil {
		conn.Close()
		t.Fatal("bridge listener is still open")
	}
}

const configPrefix = plistHeader + `<plist version="1.0"><dict>
<key>Notes</key><string>keep &amp; preserve</string>
<key>Kernel</key><dict><key>Add</key>`
const configSuffix = "</dict></dict></plist>"
const existingGraphics = `<dict><key>BundlePath</key><string>ReimsGraphics.kext</string><key>Enabled</key><false/></dict>`

func TestInjectReimsKextsIntoConfigPlist(t *testing.T) {
	for _, tc := range []struct {
		name, add string
	}{
		{"empty", "<array></array>"},
		{"self closing", "<array/>"},
		{"partially installed", `<array><!-- existing --><dict><key>BundlePath</key><string>Lilu.kext</string></dict>` + existingGraphics + "</array>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := []byte(configPrefix + tc.add + configSuffix)
			injected, changed, err := InjectReimsKextsIntoConfigPlist(original, "27.0.0", "27.99.99")
			if err != nil || !changed {
				t.Fatalf("inject changed=%v: %v", changed, err)
			}
			if !bytes.HasPrefix(injected, []byte(configPrefix)) {
				t.Fatal("injection changed the original preamble or unrelated settings")
			}
			config, err := readPlist(bytes.NewReader(injected))
			if err != nil {
				t.Fatal(err)
			}
			kernel, err := config["Kernel"].dict()
			if err != nil {
				t.Fatal(err)
			}
			var paths []string
			for _, node := range kernel["Add"].children {
				item, err := node.dict()
				if err != nil {
					t.Fatal(err)
				}
				name := item["BundlePath"].text
				paths = append(paths, name)
				if name == "Lilu.kext" || (tc.name == "partially installed" && name == "ReimsGraphics.kext") {
					continue
				}
				for key, value := range map[string]string{
					"Arch": "x86_64", "Comment": strings.TrimSuffix(name, ".kext"),
					"ExecutablePath": "Contents/MacOS/" + strings.TrimSuffix(name, ".kext"),
					"MinKernel":      "27.0.0", "MaxKernel": "27.99.99", "PlistPath": "Contents/Info.plist",
				} {
					if item[key] == nil || item[key].text != value {
						t.Errorf("%s %s did not contain %q", name, key, value)
					}
				}
				if item["Enabled"] == nil || item["Enabled"].name != "true" {
					t.Errorf("%s not enabled", name)
				}
			}
			want := []string{"Graft.kext", "RgfxGate.kext", "ReimsGraphics.kext"}
			if tc.name == "partially installed" {
				want = append([]string{"Lilu.kext"}, want...)
				if !bytes.Contains(injected, []byte(existingGraphics)) {
					t.Fatal("existing ReimsGraphics entry was changed")
				}
			}
			if !slices.Equal(paths, want) {
				t.Fatalf("got order %v, want %v", paths, want)
			}
			repeated, changed, err := InjectReimsKextsIntoConfigPlist(injected, "27.0.0", "27.99.99")
			if err != nil || changed || !bytes.Equal(injected, repeated) {
				t.Fatalf("repeated injection changed=%v: %v", changed, err)
			}
		})
	}

	for _, bad := range []string{
		"<plist><dict>",
		"<plist><dict><key>Kernel</key></dict></plist>",
		configPrefix + "<dict/>" + configSuffix,
		configPrefix + "<array><dict><key>BundlePath</key><true/></dict></array>" + configSuffix,
	} {
		if _, changed, err := InjectReimsKextsIntoConfigPlist([]byte(bad), "", ""); err == nil || changed {
			t.Errorf("invalid plist was accepted: %q", bad)
		}
	}
}

func TestEnsureAPFSConfigInPlist(t *testing.T) {
	const otherDriver = `<dict><key>Path</key><string>OpenRuntime.efi</string><key>Enabled</key><true/></dict>`
	const apfsDriver = `<dict><key>Arguments</key><string>keep</string><key>Path</key><string>APFS.efi</string><key>Enabled</key>`
	for _, tc := range []struct {
		name, apfs, drivers    string
		hasDriver, wantChanged bool
	}{
		{"add missing driver", "<dict><key>GlobalConnect</key><false/></dict>", "<array/>", true, true},
		{"insert GlobalConnect and enable driver", "<dict />", "<array>" + otherDriver + apfsDriver + "<false></false></dict></array>", true, true},
		{"enable GlobalConnect", "<dict><key>GlobalConnect</key><false /></dict>", "<array>" + otherDriver + apfsDriver + "<true/></dict></array>", true, true},
		{"already configured", "<dict><key>GlobalConnect</key><true/></dict>", "<array>" + apfsDriver + "<true/></dict></array>", true, false},
		{"no driver file", "<dict><key>GlobalConnect</key><false/></dict>", "<array/>", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Drivers precedes APFS so offsets must be applied in source order.
			const prefix = plistHeader + `<plist version="1.0"><dict><key>UEFI</key><dict><key>Drivers</key>`
			original := []byte(prefix + tc.drivers + "<key>APFS</key>" + tc.apfs + "</dict></dict></plist>")
			updated, changed, err := EnsureAPFSConfigInPlist(original, tc.hasDriver)
			if err != nil || changed != tc.wantChanged {
				t.Fatalf("changed = %t, error = %v, want changed = %t", changed, err, tc.wantChanged)
			}
			if !changed && !bytes.Equal(updated, original) {
				t.Fatal("no-op changed the plist bytes")
			}
			if !tc.hasDriver {
				return
			}
			config, err := readPlist(bytes.NewReader(updated))
			if err != nil {
				t.Fatal(err)
			}
			uefi, err := config["UEFI"].dict()
			if err != nil {
				t.Fatal(err)
			}
			apfs, err := uefi["APFS"].dict()
			if err != nil || apfs["GlobalConnect"] == nil || apfs["GlobalConnect"].name != "true" {
				t.Fatalf("GlobalConnect is not true: %s (%v)", updated, err)
			}
			var count int
			for _, element := range uefi["Drivers"].children {
				driver, err := element.dict()
				if err != nil {
					t.Fatal(err)
				}
				if !strings.EqualFold(driver["Path"].text, "apfs.efi") {
					continue
				}
				count++
				if driver["Enabled"] == nil || driver["Enabled"].name != "true" {
					t.Errorf("apfs.efi is disabled: %s", updated)
				}
				if tc.name == "add missing driver" {
					if !bytes.Contains(updated, []byte("<key>Arguments</key><string></string>")) ||
						driver["Comment"].text != "APFS driver" || driver["LoadEarly"].name != "false" {
						t.Errorf("wrong driver defaults: %s", updated)
					}
				} else if driver["Arguments"].text != "keep" {
					t.Errorf("existing driver arguments changed: %s", updated)
				}
			}
			if count != 1 || strings.Contains(tc.drivers, otherDriver) && !bytes.Contains(updated, []byte(otherDriver)) {
				t.Errorf("driver list changed unexpectedly: %s", updated)
			}
			repeated, changed, err := EnsureAPFSConfigInPlist(updated, true)
			if err != nil || changed || !bytes.Equal(repeated, updated) {
				t.Fatalf("enforcing APFS configuration twice: changed = %t, error = %v", changed, err)
			}
		})
	}
}

func TestStageAndValidateEFI(t *testing.T) {
	efiRoot, prebuilt := t.TempDir(), t.TempDir()
	for _, rel := range []string{"EFI/BOOT/BOOTx64.efi", "EFI/OC/OpenCore.efi"} {
		putTestFile(t, filepath.Join(efiRoot, filepath.FromSlash(rel)), "efi")
	}
	config := filepath.Join(efiRoot, "EFI", "OC", "config.plist")
	original := configPrefix + "<array/>" + configSuffix
	putTestFile(t, config, original)
	if err := ValidateEFITree(efiRoot); err == nil || !strings.Contains(err.Error(), "HaoExec.kext") {
		t.Fatalf("accepted EFI without HaoExec: %v", err)
	}
	kexts := filepath.Join(efiRoot, "EFI", "OC", "Kexts")
	putTestFile(t, filepath.Join(kexts, "HaoExec.kext", "Contents", "Info.plist"), "HaoExec")
	if err := ValidateEFITree(efiRoot); err != nil {
		t.Fatal(err)
	}
	putTestFile(t, filepath.Join(prebuilt, "Graft.kext", "Contents", "Info.plist"), "Graft")
	if err := StageReimsKextsToEFI(efiRoot, prebuilt); err == nil {
		t.Fatal("staged incomplete kext inputs")
	}
	if got := readTestFile(t, config); got != original {
		t.Fatal("config changed after staging failure")
	}
	for _, name := range reimsKexts {
		putTestFile(t, filepath.Join(prebuilt, name, "Contents", "Info.plist"), name)
	}
	putTestFile(t, filepath.Join(kexts, "Graft.kext", "old"), "old bundle")
	if err := StageReimsKextsToEFI(efiRoot, prebuilt); err != nil {
		t.Fatal(err)
	}
	updated := readTestFile(t, config)
	for _, name := range reimsKexts {
		if !strings.Contains(updated, "<string>"+name+"</string>") ||
			readTestFile(t, filepath.Join(kexts, name, "Contents", "Info.plist")) != name {
			t.Errorf("missing staged %s", name)
		}
	}
	if _, err := os.Stat(filepath.Join(kexts, "Graft.kext", "old")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old bundle was not replaced: %v", err)
	}
	if err := StageReimsKextsToEFI(efiRoot, prebuilt); err != nil {
		t.Fatal(err)
	}
	if got := readTestFile(t, config); got != updated {
		t.Fatal("second staging changed the configuration")
	}
	if err := ValidateEFITree(efiRoot); err != nil {
		t.Fatal(err)
	}
}

func TestStageReimsKextsToEFIWithAPFS(t *testing.T) {
	efiRoot, prebuilt := t.TempDir(), t.TempDir()
	oc := filepath.Join(efiRoot, "EFI", "OC")
	config := filepath.Join(oc, "config.plist")
	const uefi = "<key>UEFI</key><dict><key>APFS</key><dict><key>GlobalConnect</key><false/></dict><key>Drivers</key><array/></dict>"
	original := configPrefix + "<array/></dict>" + uefi + "</dict></plist>"
	putTestFile(t, config, original)
	putTestFile(t, filepath.Join(oc, "Drivers", "apfs.efi"), "APFS")
	for _, name := range reimsKexts {
		putTestFile(t, filepath.Join(prebuilt, name, "Contents", "Info.plist"), name)
	}
	if err := StageReimsKextsToEFI(efiRoot, prebuilt); err != nil {
		t.Fatal(err)
	}
	updated := readTestFile(t, config)
	for _, fragment := range []string{"<key>GlobalConnect</key><true/>", "<key>Path</key><string>apfs.efi</string>", "<string>Graft.kext</string>"} {
		if !strings.Contains(updated, fragment) {
			t.Errorf("staged plist missing %q: %s", fragment, updated)
		}
	}
	// Stage again with the kexts already configured and only APFS needing an update.
	putTestFile(t, config, strings.Replace(updated, "<key>GlobalConnect</key><true/>", "<key>GlobalConnect</key><false/>", 1))
	if err := StageReimsKextsToEFI(efiRoot, prebuilt); err != nil {
		t.Fatal(err)
	}
	if got := readTestFile(t, config); got != updated {
		t.Errorf("APFS-only staging did not restore the configuration: %s", got)
	}
}

func TestValidateImportOptions(t *testing.T) {
	dir := t.TempDir()
	opts := ImportOptions{
		Name: "goldengate-27", Dir: filepath.Join(dir, "new-vm"),
		DiskPath: filepath.Join(dir, "disk.qcow2"), OpenCorePath: filepath.Join(dir, "opencore.qcow2"),
	}
	for _, path := range []string{opts.DiskPath, opts.OpenCorePath, filepath.Join(dir, "OVMF_CODE.fd"), filepath.Join(dir, "OVMF_VARS.fd")} {
		putTestFile(t, path, "test image")
	}
	if err := ValidateImportOptions(opts); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		edit func(*ImportOptions)
	}{
		{"invalid name", func(o *ImportOptions) { o.Name = "../donor" }},
		{"missing disk", func(o *ImportOptions) { o.DiskPath = "" }},
		{"two boot sources", func(o *ImportOptions) { o.EFIDir = dir }},
		{"missing boot source", func(o *ImportOptions) { o.OpenCorePath = "" }},
		{"invalid destination", func(o *ImportOptions) { o.Dir = o.DiskPath }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := opts
			tc.edit(&invalid)
			if err := ValidateImportOptions(invalid); err == nil {
				t.Fatal("accepted invalid import options")
			}
		})
	}
}

func TestValidateBuildOptions(t *testing.T) {
	dir := t.TempDir()
	opts := BuildOptions{
		Name: "goldengate-27", Dir: dir, WorkDir: filepath.Join(dir, "work"), DonorVM: "macos-donor",
		DiskSize: "80G", DownloadIPSW: true, KDKPath: filepath.Join(dir, "kdk.dmg"),
	}
	putTestFile(t, opts.KDKPath, "KDK")
	if err := ValidateBuildOptions(opts); err != nil && !strings.Contains(err.Error(), "insufficient disk space") {
		t.Fatalf("valid options failed before free space check: %v", err)
	}
	release := opts
	release.ReleaseManifestPath = "release.json"
	if err := ValidateBuildOptions(release); err == nil || !strings.Contains(err.Error(), "release signature") {
		t.Fatalf("missing release signature: %v", err)
	}
	release.ReleaseSignaturePath = "release.sig"
	if err := ValidateBuildOptions(release); err != nil && !strings.Contains(err.Error(), "insufficient disk space") {
		t.Fatalf("valid signed options: %v", err)
	}
	release.ReleaseSignaturePath = ""
	release.AllowUnsignedRelease = true
	if err := ValidateBuildOptions(release); err != nil && !strings.Contains(err.Error(), "insufficient disk space") {
		t.Fatalf("valid unsigned options: %v", err)
	}
	for _, tc := range []struct {
		name string
		edit func(*BuildOptions)
	}{
		{"invalid name", func(o *BuildOptions) { o.Name = "golden gate" }},
		{"same donor", func(o *BuildOptions) { o.DonorVM = "GOLDENGATE-27" }},
		{"small disk", func(o *BuildOptions) { o.DiskSize = "79G" }},
		{"overflow disk size", func(o *BuildOptions) { o.DiskSize = "999999999999999999999999999999G" }},
		{"missing IPSW source", func(o *BuildOptions) { o.DownloadIPSW = false }},
		{"missing KDK", func(o *BuildOptions) { o.KDKPath = "" }},
		{"invalid work directory", func(o *BuildOptions) { o.WorkDir = o.KDKPath }},
		{"wrong IPSW", func(o *BuildOptions) {
			o.IPSWPath = makeIPSW(t, "Restore.plist", "26.7.3", "25G342")
			o.DownloadIPSW = false
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := opts
			tc.edit(&invalid)
			if err := ValidateBuildOptions(invalid); err == nil {
				t.Fatal("accepted invalid build options")
			}
		})
	}
	if err := requireFreeSpace(dir, float64(1<<33)); err == nil || !strings.Contains(err.Error(), "insufficient disk space") {
		t.Fatalf("free space check returned %v", err)
	}
}

func TestCleanupStack(t *testing.T) {
	dir := t.TempDir()
	donor := filepath.Join(dir, "donor.qcow2")
	temp := filepath.Join(dir, "session", "target.qcow2")
	putTestFile(t, donor, "donor")
	putTestFile(t, temp, "new target")
	var order []string
	closeErr := errors.New("close failed")
	var stack CleanupStack
	stack.Push(func() error {
		order = append(order, "remove")
		return os.RemoveAll(filepath.Dir(temp))
	})
	stack.Push(func() error {
		order = append(order, "close")
		return closeErr
	})
	if err := stack.Rollback(); !errors.Is(err, closeErr) || !slices.Equal(order, []string{"close", "remove"}) {
		t.Fatalf("wrong cleanup order or result: %v, %v", order, err)
	}
	if got := readTestFile(t, donor); got != "donor" {
		t.Fatalf("rollback modified donor: %q", got)
	}
	if _, err := os.Stat(temp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("rollback left target: %v", err)
	}
	if err := stack.Rollback(); err != nil || len(order) != 2 {
		t.Fatalf("repeated rollback ran cleanup again: %v, %v", order, err)
	}
	stack.Push(func() error { return errors.New("committed cleanup ran") })
	stack.Commit()
	if err := stack.Rollback(); err != nil {
		t.Fatal(err)
	}
}

func TestBuildGuestAssemblyScript(t *testing.T) {
	script := BuildGuestAssemblyScript("http://10.0.2.2:5000/", "abc'def", BuildOptions{DiskSize: "95G"})
	steps := []string{
		"set -euo pipefail\nexport PYTHONDONTWRITEBYTECODE=1\n",
		`bridge='http://10.0.2.2:5000'`, `auth='Authorization: Bearer abc'"'"'def'`, "target_gib=95",
		"df -Pk", `$bridge/progress`, "fetch_checked hao-patcher",
		"fetch_checked hao-runtime", "fetch_checked ipsw", "fetch_checked kdk", "fetch_checked opencore",
		"fetch_checked lilu", "fetch_checked cryptexfixup", "fetch_checked virtualsmc", "fetch_checked hfsplus",
		"fetch_checked tahoe-installer", `fetch psp_2.0.5 "$work/Universal-Binaries.dmg"`, "fetch_checked restore-ipsw",
		`os.link(work / "Universal-Binaries.dmg", psp)`, `check("psp_2.0.5")`, "generic-26B131",
		"pipeline/make-on-mac", "-mmacosx-version-min=26.0",
		"codesign -s - -f", `"$fl" || fl_status=$?`, `[[ $fl_status == 137 ]]`,
		"csr-active-config=03080000", "amfi_get_out_of_my_way=1", `[[ $fl_status == 2 ]]`,
		"--stage-kit --link-on-target", `--disk "$target" --confirm-disk "$target"`,
		`cp /usr/standalone/i386/apfs.efi "$oc/Drivers/apfs.efi"`,
		"\nfi\nif sudo -n test -f \"$oc/Drivers/apfs.efi\"; then\n",
		`"$python" -I -B - "$oc/config.plist"`, `driver.get("Path", "").lower() == "apfs.efi"`,
		`dict(Path="apfs.efi", Enabled=True`,
		`uefi["APFS"]["GlobalConnect"] = True`, "sudo -n tar", "$bridge/upload-efi", "progress complete 100",
	}
	for _, step := range steps {
		_, rest, found := strings.Cut(script, step)
		if !found {
			t.Fatalf("missing or out-of-order script fragment %q", step)
		}
		script = rest
	}
	if strings.Contains(guestSourceInputs, `"ocbinarydata_hfsplus", "psp_2.0.5"`) {
		t.Fatal("source build still downloads PatcherSupportPkg")
	}
	unsigned := BuildGuestAssemblyScript("http://10.0.2.2:5000", "token", BuildOptions{ReleaseManifestPath: "release.json", AllowUnsignedRelease: true}, "bundle [1].tar")
	signed := BuildGuestAssemblyScript("http://10.0.2.2:5000", "token", BuildOptions{ReleaseManifestPath: "release.json", ReleaseSignaturePath: "release.json.sig"}, "bundle [1].tar")
	if strings.Contains(unsigned, "fetch hao-release-signature") || !strings.Contains(unsigned, "tools/acquire/acquire fetch") ||
		!strings.Contains(signed, "fetch hao-release-signature") || !strings.Contains(signed, "tools/hao/hao fetch") ||
		!strings.Contains(signed, "HAO_MIRROR='http://10.0.2.2:5000/token'") {
		t.Fatal("release mode does not match the requested signature policy")
	}
	for _, script := range []string{signed, unsigned} {
		for _, fragment := range []string{`fetch 'release-asset-bundle%20%5B1%5D.tar' "$assets_dir/"'bundle [1].tar'`,
			`--assets-from "$assets_dir"`, "provide a local PatcherSupportPkg 2.0.5 file"} {
			if !strings.Contains(script, fragment) {
				t.Errorf("release script missing %q", fragment)
			}
		}
	}
}

func TestCheckHostPrereqs(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		opts HostPrereqs
		want string
	}{
		{HostPrereqs{}, "active Reims runtime"},
		{HostPrereqs{RuntimeActive: true, DonorDir: filepath.Join(dir, "absent")}, "donor VM:"},
		{HostPrereqs{RuntimeActive: true, DonorDir: dir}, "must be stopped"},
		{HostPrereqs{RuntimeActive: true, DonorDir: dir, DonorStopped: true, InjectReimsGPU: true, PrebuiltKextsDir: dir}, "Graft.kext"},
	} {
		if err := CheckHostPrereqs(tc.opts); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("prereqs = %v, want %q", err, tc.want)
		}
	}
	for _, name := range reimsKexts {
		putTestFile(t, filepath.Join(dir, name, "Contents", "Info.plist"), "fixture")
	}
	if err := CheckHostPrereqs(HostPrereqs{
		RuntimeActive: true, DonorDir: dir, DonorStopped: true, InjectReimsGPU: true, PrebuiltKextsDir: dir,
	}); err != nil {
		t.Fatal(err)
	}
}

func putTestFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
