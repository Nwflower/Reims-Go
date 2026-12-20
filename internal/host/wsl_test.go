package host

import (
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
