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
	"strings"
)

type IPSWInfo struct {
	Path           string `json:"path"`
	SizeBytes      int64  `json:"sizeBytes"`
	ProductVersion string `json:"productVersion"`
	ProductBuild   string `json:"productBuild"`
	Supported      bool   `json:"supported"`
	Reason         string `json:"reason,omitempty"`
}

func InspectIPSW(path string) (*IPSWInfo, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return nil, err
	}
	archive, err := zip.NewReader(file, stat.Size())
	if err != nil {
		return nil, fmt.Errorf("open IPSW %s: %w", path, err)
	}

	var failures []error
	for _, name := range []string{"Restore.plist", "BuildManifest.plist"} {
		contents, err := archive.Open(name)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		dict, err := readPlist(contents)
		err = errors.Join(err, contents.Close())
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", name, err))
			continue
		}
		version, build := dict["ProductVersion"], dict["ProductBuildVersion"]
		if version == nil || version.name != "string" || len(version.children) != 0 || version.text == "" ||
			build == nil || build.name != "string" || len(build.children) != 0 || build.text == "" {
			failures = append(failures, fmt.Errorf("%s: missing product version or build", name))
			continue
		}
		info := &IPSWInfo{
			Path: path, SizeBytes: stat.Size(), ProductVersion: version.text, ProductBuild: build.text,
			Supported: build.text == DefaultBuild && strings.HasPrefix(version.text, "27."),
		}
		if !info.Supported {
			info.Reason = fmt.Sprintf("expected macOS 27 build %s, got macOS %s build %s", DefaultBuild, version.text, build.text)
		}
		return info, nil
	}
	return nil, fmt.Errorf("read IPSW product information: %w", errors.Join(failures...))
}

var errDownloadSHA256Mismatch = errors.New("SHA-256 mismatch")

// DownloadFile leaves an interrupted transfer at dstPath+".part".
func DownloadFile(ctx context.Context, client *http.Client, rawURL, dstPath, expectedSHA256 string, onProgress func(written, total int64)) error {
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return err
	}
	if client == nil {
		client = http.DefaultClient
	}
	if expectedSHA256 != "" {
		if digest, err := hex.DecodeString(expectedSHA256); err != nil || len(digest) != sha256.Size {
			return errors.New("invalid expected SHA-256")
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	partPath := dstPath + ".part"
	part, err := os.OpenFile(partPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	offset, err := part.Seek(0, io.SeekEnd)
	if err == nil {
		err = transferDownload(client, req, part, offset, onProgress)
	}
	if err == nil && expectedSHA256 != "" {
		err = verifyDownload(ctx, part, expectedSHA256)
	}
	err = errors.Join(err, part.Close(), ctx.Err())
	if errors.Is(err, errDownloadSHA256Mismatch) {
		return errors.Join(err, os.Remove(partPath))
	}
	if err != nil {
		return err
	}
	return os.Rename(partPath, dstPath)
}

func transferDownload(client *http.Client, req *http.Request, part *os.File, offset int64, onProgress func(int64, int64)) error {
	req.Header.Set("User-Agent", "Reims-Go/GoldenGate")
	req.Header.Set("Accept-Encoding", "identity")
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	total := resp.ContentLength
	switch resp.StatusCode {
	case http.StatusOK:
		if err := part.Truncate(0); err != nil {
			return err
		}
		if _, err := part.Seek(0, io.SeekStart); err != nil {
			return err
		}
		offset = 0
	case http.StatusPartialContent:
		var start, end int64
		contentRange := resp.Header.Get("Content-Range")
		n, _ := fmt.Sscanf(contentRange, "bytes %d-%d/%d", &start, &end, &total)
		if n != 3 || contentRange != fmt.Sprintf("bytes %d-%d/%d", start, end, total) ||
			start != offset || end < start || total <= 0 || end != total-1 ||
			(resp.ContentLength >= 0 && resp.ContentLength != total-offset) {
			return fmt.Errorf("invalid download Content-Range %q for offset %d", contentRange, offset)
		}
	case http.StatusRequestedRangeNotSatisfiable:
		if offset > 0 && resp.Header.Get("Content-Range") == fmt.Sprintf("bytes */%d", offset) {
			if onProgress != nil {
				onProgress(offset, offset)
			}
			return nil
		}
		return fmt.Errorf("download failed: %s", resp.Status)
	default:
		return fmt.Errorf("download failed: %s", resp.Status)
	}

	if onProgress != nil {
		onProgress(offset, total)
	}
	var source io.Reader = resp.Body
	if total >= 0 {
		source = io.LimitReader(resp.Body, total-offset)
	}
	written, err := io.Copy(downloadWriter{part, func(n int64) {
		offset += n
		if onProgress != nil {
			onProgress(offset, total)
		}
	}}, source)
	if err != nil {
		return err
	}
	if total >= 0 {
		if offset != total {
			return fmt.Errorf("download ended at %d of %d bytes: %w", offset, total, io.ErrUnexpectedEOF)
		}
		if resp.ContentLength < 0 {
			if n, err := io.Copy(io.Discard, io.LimitReader(resp.Body, 1)); n != 0 || err != nil {
				return errors.Join(fmt.Errorf("download exceeded advertised range after %d bytes", written), err)
			}
		}
	}
	return nil
}

type downloadWriter struct {
	dst      io.Writer
	progress func(int64)
}

func (w downloadWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	w.progress(int64(n))
	return n, err
}

func verifyDownload(ctx context.Context, part *os.File, expected string) error {
	if _, err := part.Seek(0, io.SeekStart); err != nil {
		return err
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, downloadReader{ctx, part}); err != nil {
		return err
	}
	if digest := hex.EncodeToString(hash.Sum(nil)); !strings.EqualFold(digest, expected) {
		return fmt.Errorf("%w: got %s, expected %s", errDownloadSHA256Mismatch, digest, expected)
	}
	return nil
}

type downloadReader struct {
	ctx context.Context
	src io.Reader
}

func (r downloadReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(p)
}
