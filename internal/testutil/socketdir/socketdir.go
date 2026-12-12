// Package socketdir 为 Unix 套接字测试提供独立的短路径目录。
package socketdir

import (
	"os"
	"path/filepath"
	"testing"
)

// New 避免把完整测试名叠加到运行目录，保留 Windows sun_path 所需的长度余量。
func New(t testing.TB) string {
	t.Helper()
	base := os.Getenv("REIMS_TMP_DIR")
	if base == "" {
		base = os.TempDir()
	}
	base, err := filepath.Abs(base)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(base, "s-")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(dir) != base {
		t.Fatal("套接字测试目录超出指定临时目录")
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("清理套接字测试目录: %v", err)
		}
	})
	// A checkout's absolute prefix can exceed Darwin's 104-byte sun_path.
	// Keep cleanup anchored at the absolute path even when binding relatively.
	if len(dir) > 86 && os.PathSeparator == '/' {
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if rel, err := filepath.Rel(cwd, dir); err == nil && len(rel) < len(dir) {
			return rel
		}
	}
	return dir
}
