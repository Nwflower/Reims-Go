package networkbridge

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/Nwflower/reims-go/internal/networkmsg"
)

const tapDriverURL = "https://github.com/OpenVPN/tap-windows6/releases/download/9.27.0/dist.win10.zip"
const tapDriverSHA256 = "36e2609b7ceefedcb978ce5c48caf9e0e5af83423717c4e2e3c1d7ebca8f62a5"

// PrepareDriver 下载固定版本的独立驱动包；不向仓库或运行时包写入二进制。
func PrepareDriver(ctx context.Context, cacheDir string) (string, error) {
	dir := filepath.Join(cacheDir, "networkbridge")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	archive := filepath.Join(dir, "tap-windows-9.27.0-win10.zip")
	verify := func() bool {
		f, err := os.Open(archive)
		if err != nil {
			return false
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, io.LimitReader(f, 32<<20)); err != nil {
			return false
		}
		return fmt.Sprintf("%x", h.Sum(nil)) == tapDriverSHA256
	}
	if !verify() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, tapDriverURL, nil)
		if err != nil {
			return "", err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return "", networkmsg.Error("tap_download", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", networkmsg.Error("tap_http", nil, "status", resp.StatusCode)
		}
		f, err := os.CreateTemp(dir, "tap-download-")
		if err != nil {
			return "", err
		}
		defer os.Remove(f.Name())
		h := sha256.New()
		n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, (32<<20)+1))
		closeErr := f.Close()
		if copyErr != nil || closeErr != nil || n > 32<<20 || fmt.Sprintf("%x", h.Sum(nil)) != tapDriverSHA256 {
			return "", networkmsg.Error("tap_hash", nil)
		}
		if err := os.Rename(f.Name(), archive); err != nil {
			return "", err
		}
	}
	z, err := zip.OpenReader(archive)
	if err != nil {
		return "", err
	}
	defer z.Close()
	out := filepath.Join(dir, "tap-9.27.0-amd64")
	if err := os.MkdirAll(out, 0o700); err != nil {
		return "", err
	}
	for _, name := range []string{"OemVista.inf", "tap0901.sys", "tap0901.cat"} {
		var found *zip.File
		for _, entry := range z.File {
			if entry.Name == "dist.win10/amd64/"+name {
				found = entry
				break
			}
		}
		if found == nil || found.UncompressedSize64 > 16<<20 {
			return "", networkmsg.Error("tap_layout", nil)
		}
		r, err := found.Open()
		if err != nil {
			return "", err
		}
		f, err := os.OpenFile(filepath.Join(out, name), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			r.Close()
			return "", err
		}
		_, err = io.Copy(f, io.LimitReader(r, 16<<20))
		r.Close()
		closeErr := f.Close()
		if err != nil {
			return "", err
		}
		if closeErr != nil {
			return "", closeErr
		}
	}
	return out, nil
}
