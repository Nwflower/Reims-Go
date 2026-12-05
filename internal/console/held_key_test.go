package console

import "testing"

func TestNormalizeHeldKeyAcceptsModifiersAndKeys(t *testing.T) {
	cases := map[string]string{
		"cmd":     "meta_l",
		"Command": "meta_l",
		"option":  "alt",
		"shift":   "shift",
		"a":       "a",
		"Return":  "ret",
		"space":   "spc",
	}
	for in, want := range cases {
		got, err := NormalizeHeldKey(in)
		if err != nil || got != want {
			t.Errorf("NormalizeHeldKey(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := NormalizeHeldKey("cmd+a"); err == nil {
		t.Error("组合键不能作为单个按住的按键")
	}
}
