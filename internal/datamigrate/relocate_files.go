package datamigrate

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/Nwflower/reims-go/internal/config"
)

func copyMigration(src, dst *os.Root, stage string, files []migrationFile, advance func(int64)) error {
	work, err := dst.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer work.Close()
	if err := checkMigrationDestination(work, files); err != nil {
		return err
	}
	buf := make([]byte, 1024*1024)
	bySizeAndTime := make(map[[2]int64][]*migrationFile)
	for i := range files {
		file := &files[i]
		switch {
		case file.info.IsDir():
			err = work.Mkdir(file.name, file.info.Mode().Perm()|0o700)
		case file.link == "":
			key := [2]int64{file.info.Size(), file.info.ModTime().UnixNano()}
			links := bySizeAndTime[key]
			match := slices.IndexFunc(links, func(previous *migrationFile) bool { return os.SameFile(previous.info, file.info) })
			if match >= 0 {
				previous := links[match]
				file.hash = previous.hash
				err = work.Link(previous.name, file.name)
				advance(file.info.Size())
			} else {
				err = copyMigrationFile(src, work, file, buf, advance)
				bySizeAndTime[key] = append(links, file)
			}
		}
		if err != nil {
			return err
		}
	}
	// The target type must already exist when creating a directory link on Windows.
	for _, file := range files {
		if file.link != "" {
			if err := work.Symlink(file.link, file.name); err != nil {
				return err
			}
		}
	}
	for _, file := range files {
		switch {
		case file.link != "":
			if _, err := work.Stat(file.name); err != nil {
				return fmt.Errorf("unavailable migrated link %s: %w", file.name, err)
			}
		case file.info.Mode().IsRegular():
			if err := verifyMigrationFile(work, file, buf, advance); err != nil {
				return err
			}
		}
	}
	// Activation may populate an otherwise absent standard directory. Publish
	// these with the snapshot so a failed activation also rolls them back.
	layout := config.Config{DataRoot: filepath.Join(dst.Name(), stage)}
	if err := layout.EnsureDirs(); err != nil {
		return err
	}
	for _, file := range slices.Backward(files) {
		// Regular files already received their attributes before chmod. Check
		// them again after streaming verification, before publishing the tree.
		if err := syncMigrationXattrs(work, file, !file.info.Mode().IsRegular()); err != nil {
			return err
		}
		// Publishing merges children into a pre-existing runtime lock directory.
		if file.name == "runtimes" {
			if _, err := dst.Lstat(file.name); err == nil {
				if err := syncMigrationXattrs(dst, file, false); err != nil {
					return err
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if file.info.IsDir() {
			if err := work.Chmod(file.name, file.info.Mode()); err != nil {
				return err
			}
		}
	}
	return nil
}

func copyMigrationFile(src, dst *os.Root, file *migrationFile, buf []byte, advance func(int64)) (err error) {
	in, err := src.Open(file.name)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	if !sameMigrationInfo(file.info, info) {
		return fmt.Errorf("source file changed: %s", file.name)
	}
	out, err := dst.OpenFile(file.name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	writer := migrationWriter(out, info)
	digest := sha256.New()
	err = streamMigrationFile(in, io.MultiWriter(writer, digest), info.Size(), buf, advance)
	if err = errors.Join(err, writer.Close()); err != nil {
		return err
	}
	digest.Sum(file.hash[:0])
	if err := syncFileXattrs(out, file.xattrs, true); err != nil {
		return err
	}
	if err := dst.Chtimes(file.name, info.ModTime(), info.ModTime()); err != nil {
		return err
	}
	if err := out.Chmod(info.Mode()); err != nil {
		return err
	}
	return out.Sync()
}

func cleanMigration(src, dst *os.Root, files []migrationFile, advance func(int64)) error {
	var errs []error
	buf := make([]byte, 1024*1024)
	for _, file := range slices.Backward(files) {
		if !file.owned {
			continue
		}
		if err := cleanMigrationFile(src, dst, file, buf, advance); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func cleanMigrationFile(src, dst *os.Root, file migrationFile, buf []byte, advance func(int64)) error {
	current, err := src.Lstat(file.name)
	if err != nil {
		return err
	}
	if !sameMigrationInfo(file.info, current) {
		return fmt.Errorf("retained changed source file %s", file.name)
	}
	copy, err := dst.Lstat(file.name)
	if err != nil {
		return err
	}
	if copy.Mode().Type() != current.Mode().Type() {
		return fmt.Errorf("retained source file with missing copy: %s", file.name)
	}
	switch {
	case current.Mode().IsRegular():
		if err := verifyMigrationFile(src, file, buf, advance); err != nil {
			return err
		}
		// A large disk can take seconds to hash. Confirm the name still
		// refers to the verified file immediately before unlinking it.
		current, err = src.Lstat(file.name)
		if err != nil {
			return err
		}
		if !sameMigrationInfo(file.info, current) {
			return fmt.Errorf("retained changed source file %s", file.name)
		}
	case current.IsDir():
		entries, err := fs.ReadDir(src.FS(), file.name)
		if err != nil {
			return err
		}
		// An active process can still hold a sync file or a socket. Removing
		// only empty directories also preserves anything added since the copy.
		if len(entries) > 0 {
			return nil
		}
	}
	file.info = current
	originalAttrs := file.xattrs
	if err := readMigrationMetadata(src, &file); err != nil {
		return err
	}
	if !maps.Equal(originalAttrs, file.xattrs) {
		return fmt.Errorf("retained source with changed extended attributes: %s", file.name)
	}
	if err := syncMigrationXattrs(dst, file, false); err != nil {
		return err
	}
	return src.Remove(file.name)
}

func verifyMigrationFile(root *os.Root, file migrationFile, buf []byte, advance func(int64)) error {
	f, err := root.Open(file.name)
	if err != nil {
		return err
	}
	defer f.Close()
	digest := sha256.New()
	if err := streamMigrationFile(f, digest, file.info.Size(), buf, advance); err != nil {
		return err
	}
	if !bytes.Equal(digest.Sum(nil), file.hash[:]) {
		return fmt.Errorf("content changed: %s", file.name)
	}
	return nil
}

// Windows backup streams can be shorter (sparse extents) or longer (named
// streams) than the logical data size used by the progress bar.
func streamMigrationFile(file *os.File, dst io.Writer, size int64, buf []byte, advance func(int64)) error {
	reader := migrationReader(file)
	defer reader.Close()
	for {
		n, readErr := reader.Read(buf)
		if n > 0 {
			if _, err := dst.Write(buf[:n]); err != nil {
				return err
			}
			delta := min(size, int64(n))
			advance(delta)
			size -= delta
		}
		if readErr == io.EOF {
			advance(size)
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}
