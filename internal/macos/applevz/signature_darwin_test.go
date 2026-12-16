//go:build arm64

package applevz

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRejectUnsignedRunner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "测试 helper")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	d := New(Options{RunnerPath: path})
	if err := d.Probe(t.Context()); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("unsigned runner: %v", err)
	}
}
