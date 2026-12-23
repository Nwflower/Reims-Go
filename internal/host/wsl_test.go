package host

import (
	"errors"
	"runtime"
	"testing"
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
