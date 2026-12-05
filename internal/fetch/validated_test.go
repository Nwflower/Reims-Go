package fetch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestValidatedTransferUsesBoundPartialAndPublishesAfterValidation(t *testing.T) {
	const payload = "fake IPSW body used only in a local test"
	for _, tc := range []struct{ name, reply string }{{"resume", "matched"}, {"restart when file changes", "changed"}, {"restart on incorrect content range", "wrong-range"}} {
		t.Run(tc.name, func(t *testing.T) {
			var requests []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rangeHeader := r.Header.Get("Range")
				requests = append(requests, rangeHeader)
				w.Header().Set("ETag", `"stable"`)
				if rangeHeader != "" {
					if rangeHeader != "bytes=5-" || r.Header.Get("If-Range") != `"stable"` {
						t.Errorf("unsafe resume request: %s, %s", rangeHeader, r.Header.Get("If-Range"))
					}
					switch tc.reply {
					case "changed":
						w.Header().Set("ETag", `"changed"`)
					case "wrong-range", "matched":
						first := 5
						if tc.reply == "wrong-range" {
							first = 4
						}
						w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", first, len(payload)-1, len(payload)))
						w.WriteHeader(http.StatusPartialContent)
						fmt.Fprint(w, payload[first:])
						return
					}
				}
				fmt.Fprint(w, payload)
			}))
			defer server.Close()
			dir := t.TempDir()
			final, part := filepath.Join(dir, "restore.ipsw"), filepath.Join(dir, "restore.part.ipsw")
			for p, body := range map[string]string{part: payload[:5], part + ".etag": `"stable"`} {
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			validate := func(_ context.Context, name string) error {
				if name != part {
					t.Errorf("validation path = %s", name)
				}
				if _, err := os.Stat(final); !os.IsNotExist(err) {
					t.Error("download published before validation")
				}
				body, err := os.ReadFile(name)
				if string(body) != payload {
					t.Errorf("unexpected body: %q", body)
				}
				return err
			}
			if err := ResumeValidated(t.Context(), server.Client(), server.URL, final, part, 1024, nil, validate); err != nil {
				t.Fatal(err)
			}
			if len(requests) != 1 && tc.reply != "wrong-range" || len(requests) != 2 && tc.reply == "wrong-range" {
				t.Fatalf("requests: %v", requests)
			}
			if body, err := os.ReadFile(final); err != nil || string(body) != payload {
				t.Fatalf("final = %q, %v", body, err)
			}
			if _, err := os.Stat(part + ".etag"); !os.IsNotExist(err) {
				t.Fatalf("validator remains: %v", err)
			}
		})
	}
}

func TestValidatedTransferKeepsPartialOnPauseButRejectsInvalidImage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"first"`)
		fmt.Fprint(w, "fake body")
	}))
	defer server.Close()
	dir := t.TempDir()
	final, part := filepath.Join(dir, "restore.ipsw"), filepath.Join(dir, "restore.part.ipsw")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := ResumeValidated(ctx, server.Client(), server.URL, final, part, 1024, nil, func(ctx context.Context, _ string) error {
		cancel()
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("pause: %v", err)
	}
	if _, err := os.Stat(part); err != nil {
		t.Fatalf("pause did not keep partial: %v", err)
	}
	badImage := errors.New("not a restore image")
	err = ResumeValidated(t.Context(), server.Client(), server.URL, final, part, 1024, nil, func(context.Context, string) error { return badImage })
	if !errors.Is(err, badImage) {
		t.Fatalf("validate: %v", err)
	}
	for _, file := range []string{part, part + ".etag", final} {
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatalf("invalid image left %s: %v", file, err)
		}
	}
}
