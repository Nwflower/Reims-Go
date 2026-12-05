package fetch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/atomicfile"
)

// ResumeValidated downloads directly from the supplied client when the source
// supplies no digest. A strong ETag binds a partial to the same representation;
// only a complete, consumer-validated file is published. Do not use it for assets
// that have a published checksum (use Resume instead).
func ResumeValidated(ctx context.Context, client *http.Client, url, final, part string, maxBytes int64,
	onProgress Progress, validate func(context.Context, string) error) error {
	if onProgress == nil {
		onProgress = func(int64, int64) {}
	}
	for _, path := range []string{part, part + ".etag"} {
		if _, err := plainDownloadFile(path); err != nil {
			return err
		}
	}
	info, err := plainDownloadFile(final)
	if err != nil {
		return err
	}
	if info != nil {
		if info.Size() <= 0 || info.Size() > maxBytes {
			return errors.New("cached download has an invalid size; delete it before retrying")
		}
		onProgress(info.Size(), info.Size())
		return validate(ctx, final)
	}
	if err := streamValidated(ctx, client, url, part, maxBytes, onProgress); err != nil {
		return err
	}
	if err := validate(ctx, part); err != nil {
		if ctx.Err() != nil {
			return ctx.Err() // Keep the partial so validation can be retried.
		}
		return errors.Join(err, removeDownloadPart(part), removeDownloadPart(part+".etag"))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := removeDownloadPart(part + ".etag"); err != nil {
		return err
	}
	return os.Rename(part, final)
}

func plainDownloadFile(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("download path is not a regular file: %s", path)
	}
	return info, nil
}

func removeDownloadPart(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func streamValidated(ctx context.Context, client *http.Client, url, part string, maxBytes int64, progress Progress) error {
	info, err := plainDownloadFile(part)
	if err != nil {
		return err
	}
	var have int64
	var validator string
	if info != nil && info.Size() > 0 && info.Size() <= maxBytes {
		if tag, err := plainDownloadFile(part + ".etag"); err != nil {
			return err
		} else if tag != nil && tag.Size() <= 1024 {
			data, err := os.ReadFile(part + ".etag")
			if err != nil {
				return err
			}
			if strongETag(string(data)) {
				validator, have = string(data), info.Size()
			}
		}
	}
	retry, err := transferValidated(ctx, client, url, part, validator, have, maxBytes, progress)
	if retry && err == nil {
		_, err = transferValidated(ctx, client, url, part, "", 0, maxBytes, progress)
	}
	return err
}

func transferValidated(ctx context.Context, client *http.Client, url, part, validator string, have, maxBytes int64, progress Progress) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := NewRequest(ctx, url)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
		req.Header.Set("If-Range", validator)
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if encoding := resp.Header.Get("Content-Encoding"); encoding != "" && !strings.EqualFold(encoding, "identity") {
		return false, errors.New("download returned an unexpected content encoding")
	}
	flags, total := os.O_CREATE|os.O_WRONLY, resp.ContentLength
	switch resp.StatusCode {
	case http.StatusPartialContent:
		if have == 0 || resp.Header.Get("ETag") != validator || !validTailRange(resp.Header.Get("Content-Range"), have, resp.ContentLength) {
			if have > 0 {
				return true, nil
			}
			return false, errors.New("download returned an unsolicited partial response")
		}
		flags, total = flags|os.O_APPEND, have+resp.ContentLength
	case http.StatusOK:
		have, flags = 0, flags|os.O_TRUNC
	case http.StatusRequestedRangeNotSatisfiable:
		if have > 0 {
			return true, nil
		}
		fallthrough
	default:
		return false, fmt.Errorf("download: HTTP %d", resp.StatusCode)
	}
	if total <= 0 || total > maxBytes {
		return false, fmt.Errorf("download has an invalid content length: %d", total)
	}
	if have == 0 {
		if err := resetDownloadValidator(part, resp.Header.Get("ETag")); err != nil {
			return false, err
		}
	}
	if err := copyBody(resp.Body, cancel, part, flags, have, total, total, 45*time.Second, "restore image", progress); err != nil {
		return false, err
	}
	if info, err := plainDownloadFile(part); err != nil || info == nil || info.Size() != total {
		return false, errors.Join(errors.New("restore image download is incomplete"), err)
	}
	return false, nil
}

func resetDownloadValidator(part, tag string) error {
	if err := removeDownloadPart(part + ".etag"); err != nil {
		return err
	}
	if err := removeDownloadPart(part); err != nil {
		return err
	}
	if !strongETag(tag) {
		return nil
	}
	return atomicfile.Write(part+".etag", []byte(tag), 0o600)
}

func strongETag(tag string) bool {
	return len(tag) >= 2 && len(tag) <= 1024 && tag[0] == '"' && tag[len(tag)-1] == '"' &&
		!strings.ContainsAny(tag[1:len(tag)-1], "\"\r\n")
}

func validTailRange(header string, have, length int64) bool {
	span, totalRaw, ok := strings.Cut(strings.TrimPrefix(header, "bytes "), "/")
	firstRaw, lastRaw, found := strings.Cut(span, "-")
	first, e1 := strconv.ParseInt(firstRaw, 10, 64)
	last, e2 := strconv.ParseInt(lastRaw, 10, 64)
	total, e3 := strconv.ParseInt(totalRaw, 10, 64)
	return strings.HasPrefix(header, "bytes ") && ok && found && e1 == nil && e2 == nil && e3 == nil &&
		length > 0 && first == have && last >= first && last < total && total-last == 1 && last-first+1 == length
}
