package goldengate

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const maxEFIUploadBytes = 256 << 20

type BridgeOptions struct {
	Files         map[string]string
	FilesBySHA256 map[string]string
	EFIDestPath   string
	OnProgress    func(ProgressEvent)
}

type LoopbackBridge struct {
	Addr     string
	Token    string
	Uploaded <-chan struct{}

	server   *http.Server
	done     chan struct{}
	serveErr error
}

func StartLoopbackBridge(opts BridgeOptions) (*LoopbackBridge, error) {
	if opts.EFIDestPath == "" {
		return nil, errors.New("EFI destination path is required")
	}
	var tokenBytes [32]byte
	if _, err := rand.Read(tokenBytes[:]); err != nil {
		return nil, fmt.Errorf("generate bridge token: %w", err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	token := hex.EncodeToString(tokenBytes[:])
	auth := []byte("Bearer " + token)
	files := maps.Clone(opts.Files)
	mirrored := maps.Clone(opts.FilesBySHA256)
	uploaded := make(chan struct{})
	var uploadMu sync.Mutex

	mux := http.NewServeMux()
	serveFile := func(w http.ResponseWriter, r *http.Request, path string, ok bool) {
		if !ok {
			http.NotFound(w, r)
			return
		}
		file, err := os.Open(path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer file.Close()
		stat, err := file.Stat()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !stat.Mode().IsRegular() {
			http.Error(w, "asset is not a regular file", http.StatusInternalServerError)
			return
		}
		http.ServeContent(w, r, stat.Name(), stat.ModTime(), file)
	}
	mux.HandleFunc("GET /files/{key}", func(w http.ResponseWriter, r *http.Request) {
		path, ok := files[r.PathValue("key")]
		serveFile(w, r, path, ok)
	})
	mux.HandleFunc("GET /{token}/sha256/{digest}", func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.PathValue("token")), []byte(token)) != 1 {
			http.NotFound(w, r)
			return
		}
		path, ok := mirrored[r.PathValue("digest")]
		serveFile(w, r, path, ok)
	})
	mux.HandleFunc("POST /progress", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
			return
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var event ProgressEvent
		if err := json.Unmarshal(body, &event); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if opts.OnProgress != nil {
			opts.OnProgress(event)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /upload-efi", func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > maxEFIUploadBytes {
			http.Error(w, "EFI archive exceeds 256 MiB", http.StatusRequestEntityTooLarge)
			return
		}
		uploadMu.Lock()
		defer uploadMu.Unlock()
		select {
		case <-uploaded:
			http.Error(w, "EFI archive already uploaded", http.StatusConflict)
			return
		default:
		}
		err := writeAtomic(opts.EFIDestPath, func(dst io.Writer) error {
			_, err := io.Copy(dst, http.MaxBytesReader(w, r.Body, maxEFIUploadBytes))
			if err != nil {
				return err
			}
			return r.Context().Err()
		})
		if err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		close(uploaded)
		w.WriteHeader(http.StatusNoContent)
	})

	server := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, pattern := mux.Handler(r); pattern == "GET /{token}/sha256/{digest}" {
				mux.ServeHTTP(w, r)
				return
			}
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), auth) != 1 {
				w.Header().Set("WWW-Authenticate", "Bearer")
				http.Error(w, "invalid bridge token", http.StatusUnauthorized)
				return
			}
			mux.ServeHTTP(w, r)
		}),
	}
	bridge := &LoopbackBridge{
		Addr: listener.Addr().String(), Token: token, Uploaded: uploaded,
		server: server, done: make(chan struct{}),
	}
	go func() {
		defer close(bridge.done)
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			bridge.serveErr = err
		}
	}()
	return bridge, nil
}

func (b *LoopbackBridge) URL() string { return "http://" + b.Addr }

func (b *LoopbackBridge) GuestURL() string {
	return "http://10.0.2.2:" + b.Addr[len("127.0.0.1:"):]
}

func (b *LoopbackBridge) Close(ctx context.Context) error {
	err := b.server.Shutdown(ctx)
	if err != nil {
		err = errors.Join(err, b.server.Close())
	}
	<-b.done
	return errors.Join(err, b.serveErr)
}

func writeAtomic(path string, write func(io.Writer) error) (err error) {
	file, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(file.Name()))
		}
	}()
	if err := errors.Join(write(file), file.Close()); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return os.Rename(file.Name(), path)
}
