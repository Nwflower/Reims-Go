package applevz

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

func TestObserverCannotVetoStart(t *testing.T) {
	var out bytes.Buffer
	req := driver.StartRequest{Stderr: &out, Intents: []plugin.StartIntent{{
		PluginID: "test.observer", BlockReason: "ignored veto", Warnings: []string{"advice"}, Args: []plugin.ArgFragment{{Tokens: []string{"-usb"}}},
	}}}
	reportStartIntents(req)
	if got := out.String(); !strings.Contains(got, "advice") || !strings.Contains(got, "unsupported") || strings.Contains(got, "veto") {
		t.Fatalf("diagnostics: %s", got)
	}
}
