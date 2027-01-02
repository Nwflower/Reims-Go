package guesttools

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/guesttools/rootfs"
	"golang.org/x/net/webdav"
)

type davCacheEntry struct {
	handler    *webdav.Handler
	root       string
	readOnly   bool
	generation uint64
}

// handleWebDAV serves RFC 4918 WebDAV at /dav/<vmName>/... authenticated via
// HTTP Basic (username "reims", password = per-VM 256-bit token) or Bearer token.
func (s *Server) handleWebDAV(w http.ResponseWriter, r *http.Request) {
	vm := s.authenticate(r)
	if vm == nil {
		w.Header().Set("WWW-Authenticate", `Basic realm="ReimsShare"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	trimmed := strings.TrimPrefix(r.URL.Path, "/dav/")
	vmPart, _, _ := strings.Cut(trimmed, "/")
	if vmPart != vm.name {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if drivePath, ok := strings.CutPrefix(trimmed, vm.name+"/drives/"); ok {
		s.handleDriveWebDAV(w, r, vm, drivePath)
		return
	}
	if vm.sharedDir == "" {
		http.Error(w, "shared directory not configured", http.StatusNotFound)
		return
	}
	if !allowPROPFINDDepth(w, r) {
		return
	}
	serveRootWebDAV(w, r, "/dav/"+vm.name, false,
		func() (*webdav.Handler, error) { return s.getOrCreateDAVHandler(vm, "") },
		func(err error) { http.Error(w, err.Error(), http.StatusInternalServerError) },
	)
}

func serveRootWebDAV(w http.ResponseWriter, r *http.Request, prefix string, driveShare bool,
	getHandler func() (*webdav.Handler, error), onHandlerErr func(error)) {
	var src, dst string
	if r.Method == "MOVE" || r.Method == "COPY" {
		var status int
		src, dst, status = davTransferPaths(r, prefix, driveShare)
		if status != http.StatusOK {
			http.Error(w, http.StatusText(status), status)
			return
		}
	}
	handler, err := getHandler()
	if err != nil {
		onHandlerErr(err)
		return
	}
	if dst != "" {
		if err := handler.FileSystem.(*rootfs.RootWebDAVFS).CheckTransfer(src, dst); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				http.NotFound(w, r)
				return
			}
			http.Error(w, "invalid transfer paths", http.StatusForbidden)
			return
		}
	}
	handler.ServeHTTP(w, r)
}

func davTransferPaths(r *http.Request, prefix string, driveShare bool) (string, string, int) {
	destination, err := url.Parse(r.Header.Get("Destination"))
	if err != nil || destination.Path == "" {
		return "", "", http.StatusBadRequest
	}
	src, status := davTransferPath(r.URL.Path, prefix, driveShare)
	if status != http.StatusOK {
		return "", "", status
	}
	dst, status := davTransferPath(destination.Path, prefix, driveShare)
	if status != http.StatusOK {
		return "", "", status
	}
	if src == "." || dst == "." || dst == src || strings.HasPrefix(dst, src+"/") || strings.HasPrefix(src, dst+"/") {
		return "", "", http.StatusForbidden
	}
	if destination.Host != "" && destination.Host != r.Host {
		return "", "", http.StatusBadGateway
	}
	return src, dst, http.StatusOK
}

func davTransferPath(requestPath, prefix string, driveShare bool) (string, int) {
	rel, ok := strings.CutPrefix(requestPath, prefix)
	if !ok || (rel != "" && !strings.HasPrefix(rel, "/")) {
		return "", http.StatusForbidden
	}
	name, err := rootfs.DAVRelativePath(rel)
	if err != nil {
		return "", http.StatusBadRequest
	}
	if path.Join(prefix, name) != path.Clean(requestPath) ||
		(!driveShare && (strings.HasPrefix(rel, "/drives/") || name == "drives" || strings.HasPrefix(name, "drives/"))) {
		return "", http.StatusForbidden
	}
	return name, http.StatusOK
}

func (s *Server) handleDriveWebDAV(w http.ResponseWriter, r *http.Request, vm *vmSnapshot, drivePath string) {
	if !vm.driveSharingEnabled {
		http.Error(w, "drive sharing disabled", http.StatusForbidden)
		return
	}
	if !allowPROPFINDDepth(w, r) {
		return
	}
	drive, _, _ := strings.Cut(drivePath, "/")
	if canonical, ok := NormalizeDriveLetter(drive); !ok || drive != canonical {
		http.Error(w, "invalid drive", http.StatusBadRequest)
		return
	}
	if _, ok := vm.sharedDriveRoots[drive]; !ok {
		http.Error(w, "drive not shared", http.StatusForbidden)
		return
	}
	if (r.Method == "MOVE" || r.Method == "COPY") && r.Header.Get("Destination") != "" {
		_, _, status := davTransferPaths(r, "/dav/"+vm.name+"/drives/"+drive, true)
		if status != http.StatusOK {
			http.Error(w, http.StatusText(status), status)
			return
		}
	}
	if !allowReadOnlyDAV(w, r) {
		return
	}
	handler, err := s.getOrCreateDAVHandler(vm, drive)
	if err != nil {
		http.Error(w, "drive unavailable", http.StatusNotFound)
		return
	}
	handler.ServeHTTP(w, r)
}

func (s *Server) getOrCreateDAVHandler(vm *vmSnapshot, drive string) (*webdav.Handler, error) {
	cacheKey, prefix, root := vm.key, "/dav/"+vm.name, vm.sharedDir
	readOnly := drive != ""
	guid := vm.driveVolumeGUIDs[drive]
	if readOnly {
		cacheKey += "/drives/" + drive
		prefix += "/drives/" + drive
		root = vm.sharedDriveRoots[drive]
	}
	// Validate both sides of the unlocked filesystem probe. A competing
	// request may have populated the cache while we were opening the root.
	lookup := func() (*webdav.Handler, error) {
		live := s.vms[vm.key]
		if live == nil || live.token != vm.token {
			return nil, errors.New("VM registration changed")
		}
		if readOnly {
			if root == "" || !live.driveSharingEnabled || root != live.sharedDriveRoots[drive] ||
				!strings.EqualFold(guid, live.driveVolumeGUIDs[drive]) {
				return nil, errors.New("drive registration changed")
			}
		} else if root != live.sharedDir || vm.sharedRoot.Canonical != live.sharedRoot.Canonical {
			return nil, errors.New("shared directory registration changed")
		}
		if entry, ok := s.davCache[cacheKey]; ok && entry.root == root && entry.readOnly == readOnly {
			return entry.handler, nil
		}
		return nil, nil
	}
	s.mu.RLock()
	cached, err := lookup()
	s.mu.RUnlock()
	if cached != nil || err != nil {
		return cached, err
	}
	share := vm.sharedRoot
	if readOnly {
		abs, err := filepath.Abs(root)
		if err != nil {
			return nil, err
		}
		share = rootfs.SharedRoot{Path: abs}
	}
	fsys, err := rootfs.NewRootWebDAVFS(share, readOnly, !readOnly, nil)
	if err != nil {
		return nil, err
	}
	if readOnly {
		fsys.VerifyRoot = func(opened *os.Root) error {
			s.mu.RLock()
			cur := s.vms[vm.key]
			if cur == nil || cur.token != vm.token || !cur.driveSharingEnabled ||
				root != cur.sharedDriveRoots[drive] || !strings.EqualFold(guid, cur.driveVolumeGUIDs[drive]) {
				s.mu.RUnlock()
				return os.ErrPermission
			}
			verify := cur.verifyDriveRoot
			s.mu.RUnlock()
			if verify != nil {
				return verify(opened, root, guid)
			}
			return nil
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cached, err := lookup(); cached != nil || err != nil {
		return cached, err
	}
	handler := &webdav.Handler{
		Prefix:     prefix,
		FileSystem: fsys,
		LockSystem: webdav.NewMemLS(),
	}
	s.davCache[cacheKey] = davCacheEntry{handler: handler, root: root, readOnly: readOnly}
	return handler, nil
}
