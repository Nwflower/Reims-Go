package guesttools

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSameNamedVMsRemainIsolated(t *testing.T) {
	srv := NewServer(&memClipboard{})
	refA := vmRegistryKey("test.driver.a", "shared")
	refB := vmRegistryKey("test.driver.b", "shared")
	tokenA, tokenB := strings.Repeat("a", 64), strings.Repeat("b", 64)
	srv.RegisterVM(VMConfig{VMName: "shared", DriverID: "test.driver.a", Token: tokenA, SharedDir: t.TempDir()})
	srv.RegisterVM(VMConfig{VMName: "shared", DriverID: "test.driver.b", Token: tokenB, SharedDir: t.TempDir()})
	srv.SetPreventSleep(refA, true)
	if !srv.Status(refA, time.Minute).PreventSleep || srv.Status(refB, time.Minute).PreventSleep {
		t.Fatal("prevent-sleep state crossed VMRef boundary")
	}
	pol := ClipboardPolicy{Enabled: true, Direction: ClipboardHostToGuest}
	srv.SetVMClipboardPolicy(refA, &pol)
	if got := srv.EffectiveClipboardPolicy(refB).Direction; got == ClipboardHostToGuest {
		t.Fatal("clipboard policy crossed VMRef boundary")
	}
	handlerA, err := srv.getOrCreateDAVHandler(srv.vms[refA].vmSnapshot, "")
	if err != nil {
		t.Fatal(err)
	}
	handlerB, err := srv.getOrCreateDAVHandler(srv.vms[refB].vmSnapshot, "")
	if err != nil {
		t.Fatal(err)
	}
	if handlerA == handlerB {
		t.Fatal("WebDAV handlers crossed VMRef boundary")
	}
	req := httptest.NewRequest("GET", "/v1/ping", nil)
	req.Header.Set("Authorization", "Bearer "+tokenB)
	if vm := srv.authenticate(req); vm == nil || vm.key != refB {
		t.Fatalf("authenticated VM = %+v", vm)
	}
	if srv.Status(refA, time.Minute).Connected || !srv.Status(refB, time.Minute).Connected {
		t.Fatal("token authentication touched the same-named peer")
	}
	srv.UnregisterVM(refA)
	if _, ok := srv.vms[refA]; ok {
		t.Fatal("driver A registration remains")
	}
	if _, ok := srv.vms[refB]; !ok {
		t.Fatal("driver B registration removed")
	}
	if _, hasA := srv.davCache[refA]; hasA {
		t.Fatal("WebDAV cleanup left driver A entry")
	}
	if _, hasB := srv.davCache[refB]; !hasB {
		t.Fatal("WebDAV cleanup crossed VMRef boundary")
	}
}
