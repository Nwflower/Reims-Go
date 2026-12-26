package downloader

import (
	"net/http"
	"testing"
)

func TestContentRange(t *testing.T) {
	for _, tc := range []struct {
		value  string
		length int64
		valid  bool
	}{
		{"bytes 1-3/4", 3, true},
		{"bytes 1-3/4", -1, true},
		{"bytes 1-3/4", 4, false},
		{"items 1-3/4", 3, false},
		{"bytes +1-3/4", 3, false},
		{"bytes 3-1/4", -1, false},
		{"bytes 1-4/4", 4, false},
		{"bytes 1-3/*", 3, false},
		{"bytes 1-3/9223372036854775808", 3, false},
	} {
		resp := &http.Response{Header: http.Header{"Content-Range": {tc.value}}, ContentLength: tc.length}
		first, last, total, ok := ContentRange(resp)
		if ok != tc.valid || ok && (first != 1 || last != 3 || total != 4) {
			t.Errorf("%s (length %d): %d-%d/%d, ok=%t", tc.value, tc.length, first, last, total, ok)
		}
		resp.Header.Add("Content-Range", tc.value)
		if _, _, _, ok := ContentRange(resp); ok {
			t.Error("accepted multiple ranges")
		}
	}
}
