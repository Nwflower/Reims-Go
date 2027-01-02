package app

import "testing"

func TestNormalizeReleaseButtons(t *testing.T) {
	got, err := normalizeReleaseButtons([]string{" Left", "middle"})
	if err != nil || len(got) != 2 || got[0] != "left" || got[1] != "middle" {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, err := normalizeReleaseButtons([]string{"wheel-up"}); err == nil {
		t.Fatal("滚轮不是可按住的按键，应被拒绝")
	}
}
