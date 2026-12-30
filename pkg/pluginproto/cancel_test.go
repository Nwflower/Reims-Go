package pluginproto

import (
	"context"
	"encoding/json"
	"testing"
)

func TestCancellationUsesTypedCanonicalID(t *testing.T) {
	for _, tc := range [][2]string{{"\"a\"", "\"\\u0061\""}, {"1", "1.0"}, {"1e2", "100.00"}, {"-0", "0.000"}, {"90071992547409931", "900719925474099310e-1"}} {
		var f Inflight
		ctx, end, ok := f.Start(t.Context(), json.RawMessage(tc[0]))
		if !ok {
			t.Fatal(tc)
		}
		if _, _, ok = f.Start(t.Context(), json.RawMessage(tc[1])); ok {
			t.Fatal("accepted duplicate", tc)
		}
		f.Cancel([]byte("{\"id\":" + tc[1] + "}"))
		if ctx.Err() != context.Canceled {
			t.Fatal(tc)
		}
		end()
	}
	var f Inflight
	c, end, _ := f.Start(t.Context(), []byte("1"))
	defer end()
	f.Cancel([]byte("{\"id\":\"1\"}"))
	if c.Err() != nil || RequestKey([]byte("9007199254740993")) == RequestKey([]byte("9007199254740992")) {
		t.Fatal("different IDs conflated")
	}
}
