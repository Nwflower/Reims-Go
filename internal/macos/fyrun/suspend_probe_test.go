package fyrun

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestLiveSuspendRequiresExplicitSupport(t *testing.T) {
	for _, tc := range []struct {
		reply string
		want  bool
	}{
		{`{"persistent_suspend":{"supported":true}}`, true},
		{`{"persistent_suspend":{"supported":false,"reason":"device lost"}}`, false},
		{`{"persistent_suspend":{"supported":"yes"}}`, false},
		{`{"persistent_suspend":{}}`, false},
		{`{}`, false},
		{"", false},
	} {
		rpc := func(_ context.Context, endpoint, method string, params any) (json.RawMessage, error) {
			if endpoint != "vm" || method != "hello" || params.(map[string]int)["protocol"] != 1 {
				t.Fatal("wrong handshake")
			}
			if tc.reply == "" {
				return nil, errors.New("control disconnected")
			}
			return []byte(tc.reply), nil
		}
		s, err := liveSuspend(t.Context(), "vm", rpc)
		if s.allowed(err) != tc.want {
			t.Errorf("reply %q: %v %v", tc.reply, s, err)
		}
	}
}
