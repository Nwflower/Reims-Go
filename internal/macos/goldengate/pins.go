package goldengate

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/netproxy"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

const (
	pinnedEngineTag     = "gg-engine-000f4824-335289fb-1"
	pinnedEngineRepo    = "tqmane/reims-golden-gate"
	pinnedEngineZipName = "GoldenGateEngine-win-x64.zip"
	pinnedEngineZipSHA  = "3d1882e952cf66ef86144b06b45c60ad7d87748ab4cb42ebbd5985805c0d27bc"
	pinnedEngineZipURL  = "https://github.com/tqmane/reims-golden-gate/releases/download/" + pinnedEngineTag + "/" + pinnedEngineZipName

	pinnedBoardID = "Mac-CFF7D910A743CAAF"
	// Keep pinnedIPSWURL / pinnedIPSWSHA in sync with internal/service/image/arm.go.
	pinnedIPSWURL = "https://updates.cdn-apple.com/2026FallFCS/c202a724-db7e-4d56-917b-110aa0226507/UniversalMac_27.2.1_26B131_Restore.ipsw"
	pinnedIPSWSHA      = "233e85a09887579d47d0b195e7db72be7f204261059c6946f719acf6b300814f"
	pinnedDonorKDKURL  = "https://github.com/dortania/KdkSupportPkg/releases/download/25G342/Kernel_Debug_Kit_26.7.3_build_25G342.dmg"
	pinnedDonorKDKSHA  = "219f27c7e039b6ab3426496e0d5852d55a31d00b3d3984d855cba04377c5dba0"
	pinnedDonorInstURL = "https://swcdn.apple.com/content/downloads/02/21/142-54128-A_OWMUBNYT6S/xlorkwl2msc8dgn34ayr8dk2jm8xka68z3/InstallAssistant.pkg"
	pinnedDonorInstSHA = "3d9551b7a18c1fa2f86e7002a132ec3db34d7915fa842cb1e890480b51be4ef3"
)

type pinnedAsset struct {
	Name   string
	URL    string
	SHA256 string
}

var (
	pinnedKit = pinnedAsset{
		Name:   "GoldenGateKit-macos.tar.gz",
		URL:    "https://github.com/tqmane/reims-golden-gate/releases/download/" + pinnedEngineTag + "/GoldenGateKit-macos.tar.gz",
		SHA256: "979f1be555fe85601806f0dd046b076a791982608882e0710fa876052893aa14",
	}
	pinnedOpenCore108 = pinnedAsset{
		Name:   "OpenCore-1.0.8-RELEASE.zip",
		URL:    "https://github.com/acidanthera/OpenCorePkg/releases/download/1.0.8/OpenCore-1.0.8-RELEASE.zip",
		SHA256: "2011e8b7216ecb2645d97ea710df965947edd406846e92050b9bc4190be6d27b",
	}
	pinnedHfsPlus = pinnedAsset{
		Name:   "HfsPlus.efi",
		URL:    "https://raw.githubusercontent.com/acidanthera/OcBinaryData/c2a98980d30e39a571a2843ab26aa8d2b9188094/Drivers/HfsPlus.efi",
		SHA256: "a55b5fff36578864ba6792c4c6369c71f6f35b61dd5a853ddf8583cd36c31d8f",
	}
	pinnedLilu = pinnedAsset{
		Name:   "Lilu-1.7.2-RELEASE.zip",
		URL:    "https://github.com/acidanthera/Lilu/releases/download/1.7.2/Lilu-1.7.2-RELEASE.zip",
		SHA256: "53967d7dcfaab01023a33df2e969a89522f13d6654a6a56ac4711b62dabf3ab8",
	}
	pinnedVirtualSMC = pinnedAsset{
		Name:   "VirtualSMC-1.3.8-RELEASE.zip",
		URL:    "https://github.com/acidanthera/VirtualSMC/releases/download/1.3.8/VirtualSMC-1.3.8-RELEASE.zip",
		SHA256: "2e29a8aaf91b4eb0bcdf5913ed17e70f5cf76531122acd4132eff7813a54de8b",
	}
	pinnedPythonX8664 = pinnedAsset{
		Name:   "cpython-3.12.14+20260924-x86_64-apple-darwin-install_only.tar.gz",
		URL:    "https://github.com/astral-sh/python-build-standalone/releases/download/20260924/cpython-3.12.14%2B20260924-x86_64-apple-darwin-install_only.tar.gz",
		SHA256: "0d6a4a299908123f00bc844df737603f047ff9eba14fda6cad83f3cf3cb3a2af",
	}
	// Draft fork mirror of the compiled Win64 AMD unified Vulkan layer; before
	// upstream merge, mirror this asset under official releases or bundle it in
	// GoldenGateEngine-win-x64.zip.
	pinnedAMDUnifiedLayer = pinnedAsset{
		Name:   "reims-amd-unified-layer-win-x64.zip",
		URL:    "https://github.com/Clascheurduturfu/Reims-Go/releases/download/gg-amd-layer-v1/reims-amd-unified-layer-win-x64.zip",
		SHA256: "2d82428ffbeb48ae7f2fab5197f906ad8f91cbf48df7bc0d93df2b74b0625af4",
	}
)

var pinnedMirrorPackages = []pinnedAsset{
	{
		Name:   "ipsw_3.1.737_macOS_universal.tar.gz",
		URL:    "https://github.com/blacktop/ipsw/releases/download/v3.1.737/ipsw_3.1.737_macOS_universal.tar.gz",
		SHA256: "a871dfbd55fef19dd433bb46964460c97fa9eeb4ee7ec8c5c29934209dc79c6e",
	},
	{
		Name:   "OpenCore-1.0.5-RELEASE.zip",
		URL:    "https://github.com/acidanthera/OpenCorePkg/releases/download/1.0.5/OpenCore-1.0.5-RELEASE.zip",
		SHA256: "2608743afe81001114a85b6fba6555edbc43813b82538e1f70220aeb0662d8be",
	},
	pinnedHfsPlus,
	pinnedVirtualSMC,
	{
		Name:   "Universal-Binaries.dmg",
		URL:    "https://github.com/dortania/PatcherSupportPkg/releases/download/2.0.5/Universal-Binaries.dmg",
		SHA256: "1c290781bc726759ff37a110ffcb7182a6c6fd3d8ebce112d134d482c8de52a3",
	},
	pinnedPythonX8664,
	{
		Name:   "cpython-3.12.14+20260924-aarch64-apple-darwin-install_only.tar.gz",
		URL:    "https://github.com/astral-sh/python-build-standalone/releases/download/20260924/cpython-3.12.14%2B20260924-aarch64-apple-darwin-install_only.tar.gz",
		SHA256: "9763f43db2481a6af36af82ec40302aab7a73632f880129d07a6e81aec846277",
	},
	{Name: "certifi-2026.10.18-py3-none-any.whl", URL: "https://files.pythonhosted.org/packages/08/ba/95dd616042484f7c83a06974388b37b837732740ee70bc5dc715b5fcd55a/certifi-2026.10.18-py3-none-any.whl", SHA256: "73191c47aaa79da394e8fee2dbc2ec827432cab56311122c9e47abf79e390f62"},
	{Name: "charset_normalizer-3.5.2-cp312-cp312-macosx_10_13_universal2.whl", URL: "https://files.pythonhosted.org/packages/e7/c8/693809898870237d82785a03f3b2b58fe4c9f14669f84a7d4e623c92a59e/charset_normalizer-3.5.2-cp312-cp312-macosx_10_13_universal2.whl", SHA256: "ed2a239c0ea213acc1908150a3037257083c7c083128f1a4cec2ec4b97dca491"},
	{Name: "idna-3.20-py3-none-any.whl", URL: "https://files.pythonhosted.org/packages/58/a2/bb081bab032533a855d44de1d56f8e8426114ff1ba5d1f07a438a0a654f8/idna-3.20-py3-none-any.whl", SHA256: "ab7ae7122974553370f0bdb919e1a960b2cd1bc1ef0276416d896db81c14582c"},
	{Name: "markdown2-2.5.5-py3-none-any.whl", URL: "https://files.pythonhosted.org/packages/43/af/4b3891eb0a49d6cfd5cbf3e9bf514c943afc2b0f13e2c57cc57cd88ecc21/markdown2-2.5.5-py3-none-any.whl", SHA256: "be798587e09d1f52d2e4d96a649c4b82a778c75f9929aad52a2c95747fa26941"},
	{Name: "packaging-26.3-py3-none-any.whl", URL: "https://files.pythonhosted.org/packages/63/34/ba1c580383c9eada3711951fef0795c80b829a078d72188184bcab9dd527/packaging-26.3-py3-none-any.whl", SHA256: "d7193f7c8e4e93f444fde0262bf90af30e16fa0ad0ad44cb553c87339b23cd1c"},
	{Name: "py_applescript-1.0.3-py3-none-any.whl", URL: "https://files.pythonhosted.org/packages/9b/f6/fed1fb7eb1603ad50accbb5c4e1f0c5f8f7d164acd2619f062d20c2a7858/py_applescript-1.0.3-py3-none-any.whl", SHA256: "eb21dfc6e845a40be602372a5c3d6317f7ad3c999c2c355a00d1a19bdb1d57c0"},
	{Name: "py_sip_xnu-1.0.4-py3-none-any.whl", URL: "https://files.pythonhosted.org/packages/69/4e/d29c149199d98e79089f63dcf740f0dea44cf78e982b4e215fe710203e50/py_sip_xnu-1.0.4-py3-none-any.whl", SHA256: "2db9f1697bf737e1d6b1b2d59e8fce6cecbe3d701133f929cdd06dd33221c904"},
	{Name: "pyobjc_core-12.2.2-cp312-cp312-macosx_10_13_universal2.whl", URL: "https://files.pythonhosted.org/packages/86/b2/bbf7f049880ab40d110e66f25122342a1f6c98d6fe3c59bb98985503c660/pyobjc_core-12.2.2-cp312-cp312-macosx_10_13_universal2.whl", SHA256: "122e6ad302a2abf5d4d4adb0156db751600ddf2768441696cba17b31323085e7"},
	{Name: "pyobjc_framework_applescriptkit-12.2.2-py2.py3-none-any.whl", URL: "https://files.pythonhosted.org/packages/d3/d3/648c25c045c10404b91dd670943574bee5f4d1e8c41c7917f4ec7c990b32/pyobjc_framework_applescriptkit-12.2.2-py2.py3-none-any.whl", SHA256: "73bf591f02c33d50ee72e876de9afe767c5a35776ac0777e567bb24a0fb08d26"},
	{Name: "pyobjc_framework_applescriptobjc-12.2.2-py2.py3-none-any.whl", URL: "https://files.pythonhosted.org/packages/1a/44/a15a313c94d2e0f1793a71783120d0c1d5cf9d5f8e2a6c3f15f682b63cb1/pyobjc_framework_applescriptobjc-12.2.2-py2.py3-none-any.whl", SHA256: "862e3f31d3c1a955326b8f7556194ce6a7703246eec93aacc73892d5860df59e"},
	{Name: "pyobjc_framework_cocoa-12.2.2-cp312-cp312-macosx_10_13_universal2.whl", URL: "https://files.pythonhosted.org/packages/fd/2f/b67e73d8bc367e03fe7861cd9c49fff9dcfa6db83bc0630c0adcfb25b7fa/pyobjc_framework_cocoa-12.2.2-cp312-cp312-macosx_10_13_universal2.whl", SHA256: "e106f395531e67694376b0f1184612cbeea3ec8b9bf56b55ef41d026171d2a2d"},
	{Name: "requests-2.34.2-py3-none-any.whl", URL: "https://files.pythonhosted.org/packages/a0/f4/c67b0b3f1b9245e8d266f0f112c500d50e5b4e83cb6f3b71b6528104182a/requests-2.34.2-py3-none-any.whl", SHA256: "2a0d60c172f83ac6ab31e4554906c0f3b3588d37b5cb939b1c061f4907e278e0"},
	{Name: "urllib3-2.8.0-py3-none-any.whl", URL: "https://files.pythonhosted.org/packages/92/9d/c4e665119135114480843e7ab388fa94d8480650450e6f8e26b70d323a4c/urllib3-2.8.0-py3-none-any.whl", SHA256: "0cf3cae568d36aa9576b28dfb35f11328f1cb974ca7647d9475ebb86c75ac6e3"},
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func newDownloadClient() *http.Client {
	c := netproxy.NewClient()
	c.Timeout = 0
	return c
}

// ensurePinnedFile downloads asset into cacheDir/sha256/<sha> (verifying SHA-256).
func ensurePinnedFile(ctx context.Context, client *http.Client, cacheDir string, asset pinnedAsset, onProgress func(done, total int64)) (string, error) {
	sha := strings.ToLower(strings.TrimSpace(asset.SHA256))
	dest := filepath.Join(cacheDir, "sha256", sha)
	if sha == "" {
		dest = filepath.Join(cacheDir, asset.Name)
	}
	if info, err := os.Stat(dest); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		if sha == "" {
			return dest, nil
		}
		if got, err := sha256File(dest); err == nil && strings.EqualFold(got, sha) {
			return dest, nil
		}
		_ = os.Remove(dest)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	if client == nil {
		client = newDownloadClient()
	}

	part := dest + ".part"
	var have int64
	if info, err := os.Stat(part); err == nil && info.Mode().IsRegular() {
		have = info.Size()
	}
	for attempt := range 3 {
		if err := downloadOnce(ctx, client, asset.URL, part, have, onProgress); err != nil {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if attempt == 2 {
				return "", fmt.Errorf("download %s: %w", asset.Name, err)
			}
			time.Sleep(time.Duration(attempt+1) * time.Second)
			if info, statErr := os.Stat(part); statErr == nil {
				have = info.Size()
			}
			continue
		}
		break
	}
	if sha != "" {
		got, err := sha256File(part)
		if err != nil {
			return "", err
		}
		if !strings.EqualFold(got, sha) {
			_ = os.Remove(part)
			return "", fmt.Errorf("SHA-256 mismatch for %s (got %s, want %s)", asset.Name, got, sha)
		}
	}
	if err := atomicfile.ReplaceFile(part, dest); err != nil {
		return "", err
	}
	return dest, nil
}

func downloadOnce(ctx context.Context, client *http.Client, rawURL, partPath string, have int64, onProgress func(done, total int64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Reims-Go/1.0")
	if have > 0 {
		req.Header.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		return nil
	}
	if resp.StatusCode == http.StatusOK {
		have = 0
	} else if resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, rawURL)
	}

	flags := os.O_CREATE | os.O_WRONLY
	if have > 0 {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	out, err := os.OpenFile(partPath, flags, 0o644)
	if err != nil {
		return err
	}
	defer out.Close()

	total := int64(0)
	if resp.ContentLength > 0 {
		total = have + resp.ContentLength
	}
	done := have
	buf := make([]byte, 1<<20)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
			done += int64(n)
			if onProgress != nil && total > 0 {
				onProgress(done, total)
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	return out.Close()
}

func extractZipArchive(zipPath, dstDir string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer r.Close()
	cleanDst := filepath.Clean(dstDir) + string(os.PathSeparator)
	for _, f := range r.File {
		rel := filepath.FromSlash(strings.TrimPrefix(f.Name, "/"))
		target := filepath.Join(dstDir, rel)
		if !strings.HasPrefix(filepath.Clean(target)+string(os.PathSeparator), cleanDst) && filepath.Clean(target) != filepath.Clean(dstDir) {
			return fmt.Errorf("unsafe zip entry path: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, f.Mode()|0o644)
		if err != nil {
			rc.Close()
			return err
		}
		_, copyErr := io.Copy(out, rc)
		closeErr := errors.Join(rc.Close(), out.Close())
		if copyErr != nil || closeErr != nil {
			return errors.Join(copyErr, closeErr)
		}
	}
	return nil
}

func readZipMember(r *zip.ReadCloser, candidates ...string) ([]byte, error) {
	byName := make(map[string]*zip.File, len(r.File))
	for _, f := range r.File {
		byName[strings.TrimPrefix(f.Name, "/")] = f
	}
	for _, c := range candidates {
		if f, ok := byName[c]; ok {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			data, rerr := io.ReadAll(rc)
			_ = rc.Close()
			return data, rerr
		}
	}
	return nil, fmt.Errorf("zip missing %v", candidates)
}

func extractKextFromZip(zipPath, kextName, dstKextsDir string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer r.Close()
	marker := kextName + ".kext/Contents/"
	prefix := ""
	for _, f := range r.File {
		if idx := strings.Index(f.Name, marker); idx >= 0 {
			prefix = f.Name[:idx] + kextName + ".kext/"
			break
		}
	}
	if prefix == "" {
		return fmt.Errorf("%s.kext not found in %s", kextName, zipPath)
	}
	for _, f := range r.File {
		if !strings.HasPrefix(f.Name, prefix) || f.FileInfo().IsDir() {
			continue
		}
		rel := strings.TrimPrefix(f.Name, prefix)
		dst := filepath.Join(dstKextsDir, kextName+".kext", filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		data, rerr := io.ReadAll(rc)
		_ = rc.Close()
		if rerr != nil {
			return rerr
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}
