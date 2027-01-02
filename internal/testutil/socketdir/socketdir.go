// Package socketdir 为 Unix 套接字测试提供独立的短路径目录。
package socketdir

import (
	"os"
	"path/filepath"
	"testing"
)

const socketDirBudget = 86

// New 避免把完整测试名叠加到运行目录，保留 Windows sun_path 所需的长度余量。
func New(t testing.TB) string {
	t.Helper()
	if path := allocate(t, preferredBase(t)); path != "" {
		return path
	}
	if path := allocate(t, fallbackBase(t)); path != "" {
		return path
	}
	t.Fatal("unable to allocate a Unix socket directory within sun_path limits")
	return ""
}

// NewAbsolute 供要求绝对路径的端点使用。Unix 上固定放在 /tmp，避免检出目录过长。
func NewAbsolute(t testing.TB) string {
	t.Helper()
	base := ""
	if os.PathSeparator == '/' {
		base = "/tmp"
	}
	dir, err := os.MkdirTemp(base, "rg-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("清理套接字测试目录: %v", err)
		}
	})
	return dir
}

func preferredBase(t testing.TB) string {
	t.Helper()
	base := os.Getenv("REIMS_TMP_DIR")
	if base == "" {
		base = os.TempDir()
	}
	abs, err := filepath.Abs(base)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func fallbackBase(t testing.TB) string {
	t.Helper()
	if root := repositoryRoot(); root != "" {
		base := filepath.Join(root, ".debug", "tmp")
		if err := os.MkdirAll(base, 0o700); err != nil {
			t.Fatal(err)
		}
		abs, err := filepath.Abs(base)
		if err != nil {
			t.Fatal(err)
		}
		return abs
	}
	if os.PathSeparator == '/' {
		return "/tmp"
	}
	abs, err := filepath.Abs(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func allocate(t testing.TB, base string) string {
	t.Helper()
	dir, err := os.MkdirTemp(base, "s-")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(dir) != base {
		_ = os.RemoveAll(dir)
		t.Fatal("套接字测试目录超出指定临时目录")
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("清理套接字测试目录: %v", err)
		}
	})
	// A checkout's absolute prefix can exceed Darwin's 104-byte sun_path and
	// Windows AF_UNIX's 108-byte sun_path. Keep cleanup anchored at the
	// absolute path even when binding relatively.
	return bindPath(dir)
}

func bindPath(dir string) string {
	if len(dir) <= socketDirBudget {
		return dir
	}
	cwd, err := os.Getwd()
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(cwd, dir)
	if err != nil || len(rel) >= len(dir) || len(rel) > socketDirBudget {
		return ""
	}
	return rel
}

func repositoryRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}
