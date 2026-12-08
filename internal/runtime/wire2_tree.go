package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
)

// The release digest covers the sorted slash-separated names, a zero byte
// after each name, and its binary SHA-256. It covers DLLs and firmware too.
var verifiedWire2Trees sync.Map // directory -> *verifiedWire2Tree

type verifiedWire2Tree struct {
	mu    sync.Mutex
	files map[string]wire2FileProof
}

type wire2FileProof struct {
	info    os.FileInfo
	changed int64
	sum     [sha256.Size]byte
}

func verifyWire2Tree(dir, want string, strict bool) error {
	entry, _ := verifiedWire2Trees.LoadOrStore(dir, &verifiedWire2Tree{})
	state := entry.(*verifiedWire2Tree)
	state.mu.Lock()
	defer state.mu.Unlock()
	rootInfo, err := os.Lstat(dir)
	if err != nil {
		state.files = nil
		return err
	}
	if !rootInfo.IsDir() || wire2Redirect(rootInfo) {
		return fmt.Errorf("invalid wire-2 runtime directory %s", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()

	files := make(map[string]wire2FileProof, len(state.files))
	var names []string
	err = fs.WalkDir(root.FS(), ".", func(rel string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		node, err := e.Info()
		if err != nil {
			return err
		}
		if wire2Redirect(node) {
			return fmt.Errorf("unexpected link or reparse point at %s", rel)
		}
		if e.IsDir() {
			return nil
		}
		if !e.Type().IsRegular() {
			return fmt.Errorf("unexpected file type at %s", rel)
		}
		f, err := root.Open(filepath.FromSlash(rel))
		if err != nil {
			return err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || wire2Redirect(info) {
			return fmt.Errorf("unexpected file type at %s", rel)
		}
		now := wire2FileProof{info: info, changed: wire2ChangeTime(f)}
		old := state.files[rel]
		same := old.info != nil && old.info.Size() == info.Size() &&
			old.info.ModTime().Equal(info.ModTime()) && os.SameFile(old.info, info)
		// Strict verification (install, activation, and cold boot) always hashes
		// file bytes rather than trusting cached digests: Windows NTFS ChangeTime
		// advances on the coarse system clock tick and can also be written via
		// FILE_BASIC_INFO. Non-strict checks keep using ChangeTime when available
		// to invalidate cached digests if LastWriteTime is restored.
		if !strict && same && old.changed == now.changed {
			now.sum = old.sum
		} else {
			hash := sha256.New()
			if _, err := io.Copy(hash, f); err != nil {
				return err
			}
			copy(now.sum[:], hash.Sum(nil))
		}
		files[rel] = now
		names = append(names, rel)
		return nil
	})
	if err != nil {
		state.files = nil
		return err
	}
	slices.Sort(names)
	tree := sha256.New()
	for _, name := range names {
		io.WriteString(tree, name)
		tree.Write([]byte{0})
		file := files[name]
		tree.Write(file.sum[:])
	}
	if hex.EncodeToString(tree.Sum(nil)) != want {
		state.files = nil
		return fmt.Errorf("runtime files in %s do not match the verified wire-2 release", dir)
	}
	state.files = files
	return nil
}
