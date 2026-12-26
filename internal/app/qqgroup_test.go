package app

import (
	"context"
	"testing"
)

func TestQQGroupBrowserLink(t *testing.T) {
	a := new(App)
	if a.CanOpenQQGroup() || a.OpenQQGroup() == nil {
		t.Fatal("opening the invitation requires a window context")
	}
	a.ctx = context.Background()
	if !a.CanOpenQQGroup() {
		t.Fatal("a browser link should not require a local QQ client")
	}
	if url, err := validateExternalHTTPSURL(qqGroupShortURL); err != nil || url != "https://qm.qq.com/q/TBmRJlVbSo" {
		t.Fatalf("unexpected group invitation %q, %v", url, err)
	}
}
