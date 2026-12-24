package host

import (
	"encoding/binary"
	"errors"
	"runtime"
	"testing"
	"unicode/utf16"
)

func TestProbeWSLReadOnly(t *testing.T) {
	st := ProbeWSL()
	if st == nil {
		t.Fatal("ProbeWSL returned nil")
	}
	if runtime.GOOS != "windows" {
		if st.State != Unsupported || st.Ready {
			t.Fatalf("non-Windows WSLStatus = %+v, want unsupported/false", st)
		}
		return
	}
	switch st.State {
	case Ready:
		if !st.Ready || st.ExePath == "" {
			t.Fatalf("ready WSLStatus missing ExePath: %+v", st)
		}
	case NotReady:
		if st.Ready {
			t.Fatalf("not_ready WSLStatus must have Ready=false: %+v", st)
		}
	default:
		t.Fatalf("unexpected Windows WSLStatus state: %+v", st)
	}
}

func TestClassifyWSLStatusOutput(t *testing.T) {
	exitErr := errors.New("exit status 1")
	if ready, fb, _ := classifyWSLStatusOutput(exitErr, []byte("Windows Subsystem for Linux has no installed distributions.\r\nDefault Version: 2\r\n")); !ready || fb {
		t.Fatalf("expected ready=true for zero-distro WSL host, got ready=%v fb=%v", ready, fb)
	}
	if ready, fb, _ := classifyWSLStatusOutput(exitErr, []byte("Invalid command line option: --status\r\n")); ready || !fb {
		t.Fatalf("expected fallback for legacy wsl.exe without --status, got ready=%v fb=%v", ready, fb)
	}
	if ready, _ := classifyWSLListOutput(exitErr, []byte("没有已安装的分发。")); !ready {
		t.Fatalf("expected ready=true for zero-distro zh-CN --list output")
	}
	if ready, fb, detail := classifyWSLStatusOutput(exitErr, []byte("Windows Subsystem for Linux is not installed.")); ready || fb || detail == "" {
		t.Fatalf("expected not_ready with detail for uninstalled WSL, got ready=%v fb=%v detail=%q", ready, fb, detail)
	}
}

func encodeTestUTF16LE(s string) []byte {
	u16 := utf16.Encode([]rune(s))
	buf := make([]byte, len(u16)*2)
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(buf[i*2:], v)
	}
	return buf
}

func TestClassifyWSLOutputUTF16LEWithoutBOMCJK(t *testing.T) {
	exitErr := errors.New("exit status 1")
	for _, sample := range []string{"没有已安装的分发。\r\n", "没有已安装的分发"} {
		raw := encodeTestUTF16LE(sample)
		if ready, _ := classifyWSLListOutput(exitErr, raw); !ready {
			t.Fatalf("expected ready=true for un-BOM'd UTF-16LE CJK sample %q", sample)
		}
		if ready, fb, _ := classifyWSLStatusOutput(exitErr, raw); !ready || fb {
			t.Fatalf("expected ready=true, fb=false for un-BOM'd UTF-16LE CJK sample %q", sample)
		}
	}
}
