//go:build darwin && cgo

package app

import (
	"os"
	"testing"
)

func TestMacQQProtocolHandler(t *testing.T) {
	mode := os.Getenv("REIMS_TEST_MAC_QQ")
	if mode != "1" && mode != "launch" {
		t.Skip("requires QQ registered as the tencent URL handler in a macOS desktop session")
	}
	a := new(App)
	if !a.CanOpenQQGroup() {
		t.Fatal("Launch Services did not resolve the QQ group link to the QQ app")
	}
	if mode == "launch" {
		if err := a.OpenQQGroup(); err != nil {
			t.Fatal(err)
		}
	}
}
