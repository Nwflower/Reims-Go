package guestlink

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/guesttools"
)

func TestMigrationAndExplicitChoice(t *testing.T) {
	for _, tc := range []struct {
		name          string
		legacy        *guesttools.VMConfig
		mounted, want bool
	}{
		{"fresh", nil, false, false},
		{"attached", nil, true, true},
		{"existing_token", &guesttools.VMConfig{Token: strings.Repeat("a", 64)}, false, true},
		{"existing_share", &guesttools.VMConfig{SharedDir: "saved"}, false, true},
		{"disabled_beats_media", &guesttools.VMConfig{IntegrationEnabled: new(false), SharedDir: "saved"}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.legacy != nil {
				if err := guesttools.SaveVMConfig(dir, *tc.legacy); err != nil {
					t.Fatal(err)
				}
			}
			c, err := Configure(nil, dir, "mac", tc.mounted, nil)
			if err != nil || c.IntegrationEnabled == nil || *c.IntegrationEnabled != tc.want || (c.Token != "") != tc.want {
				t.Fatalf("migrating %s: %v", tc.name, err)
			}
			saved, ok := guesttools.ReadVMConfig(dir)
			if !ok || saved.IntegrationEnabled == nil || saved.Token != c.Token || saved.PolicyGen != c.PolicyGen {
				t.Fatal("policy not persisted")
			}
			if tc.legacy != nil && (tc.legacy.SharedDir != c.SharedDir || tc.legacy.Token != "" && tc.legacy.Token != c.Token) {
				t.Fatal("lost user configuration")
			}
		})
	}
}

func TestMixedVMRevokeAndRestart(t *testing.T) {
	s := guesttools.NewTransportServer(nil)
	s.ManageRegistrations()
	defer s.Close(context.Background())
	if s.Port() != 0 {
		t.Fatal("idle service listening")
	}
	a, b := t.TempDir(), t.TempDir()
	start := func(dir, name string) guesttools.VMConfig {
		t.Helper()
		c, err := Configure(s, dir, name, false, new(true))
		if err != nil {
			t.Fatal(err)
		}
		c, err = Prepare(s, dir, name, filepath.Join(dir, "shared"), Port(s), c)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = Publish(s, dir, &c, c, nil, nil); err != nil {
			t.Fatal(err)
		}
		if st := Status(s, c); !st.DesiredEnabled || !st.EffectiveEnabled || st.InstanceGen == 0 {
			t.Fatal(st)
		}
		return c
	}
	one, two := start(a, "a"), start(b, "b")
	addr := fmt.Sprintf("127.0.0.1:%d", one.Port)
	client := &http.Client{Timeout: 3 * time.Second}
	request := func(c guesttools.VMConfig, path string) int {
		req, _ := http.NewRequest("GET", "http://"+addr+path, nil)
		req.Header.Set("Authorization", "Bearer "+c.Token)
		res, err := client.Do(req)
		if err != nil {
			return 0
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	done := make(chan int, 1)
	go func() { done <- request(two, "/v1/text-input?wait=25") }()
	deadline := time.Now().Add(time.Second)
	for !s.IsConnected("b", time.Minute) {
		if time.Now().After(deadline) {
			t.Fatal("poll not admitted")
		}
		time.Sleep(time.Millisecond)
	}
	life, _ := s.Instance("b")
	off, err := Configure(s, b, "b", true, new(false))
	if err != nil || life.Err() == nil || off.PolicyGen <= two.PolicyGen || off.SharedDir != two.SharedDir || off.Token != "" || s.HostDropToken("", "b") != "" || s.HasVM("b") {
		t.Fatal("revoke failed", err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("poll not canceled")
	}
	if _, err = s.ActivateVM(two); !errors.Is(err, guesttools.ErrIntegrationDisabled) {
		t.Fatal("late registration admitted", err)
	}
	if _, err = s.EnsureManagementNetwork(two); err == nil {
		t.Fatal("stale relay admitted")
	}
	if len(guesttools.ToolsProvisionFiles(off))+len(guesttools.ToolsDiskFiles(off)) != 0 {
		t.Fatal("disabled media")
	}
	if request(one, "/v1/ping") != 200 || request(two, "/v1/ping") != 401 || s.Port() != one.Port {
		t.Fatal("mixed registration failure")
	}
	s.UnregisterVM("a")
	if _, err := s.ActivateVM(one); err == nil {
		t.Fatal("stopped instance revived")
	}
	if s.Port() != 0 {
		t.Fatal("listener remained")
	}
	if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		conn.Close()
		t.Fatal("idle listener accepted a reconnect")
	}
	next := start(b, "b")
	if next.Token == two.Token || next.InstanceGen <= two.InstanceGen || next.PolicyGen <= off.PolicyGen {
		t.Fatal("stale instance")
	}
	if _, err = s.ActivateVM(two); err == nil {
		t.Fatal("old token replaced new instance")
	}
}

func TestInactiveAndRetiredTransports(t *testing.T) {
	s := guesttools.NewTransportServer(nil)
	s.ManageRegistrations()
	dir := t.TempDir()
	c, err := guesttools.LoadOrCreateVMConfig(dir, "mac", filepath.Join(dir, "share"), Port(s))
	if err != nil {
		t.Fatal(err)
	}
	s.RegisterVM(c)
	if _, err := os.Stat(c.SharedDir); !os.IsNotExist(err) || s.Port() != 0 || s.HasVM("mac") {
		t.Fatal("offline staging exposed services")
	}
	var stopped atomic.Bool
	if _, err := Publish(s, dir, &c, c, nil, func(time.Time) bool { return stopped.Load() }); err != nil {
		t.Fatal(err)
	}
	stopped.Store(true)
	deadline := time.Now().Add(2 * time.Second)
	for s.Port() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("VM exit left listener")
		}
		time.Sleep(time.Millisecond)
	}
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			cfg := c
			cfg.VMName = fmt.Sprint(i)
			for range 12 {
				_, _ = s.ActivateVM(cfg)
				s.UnregisterVM(cfg.VMName)
			}
		})
	}
	wg.Go(func() { _ = s.Close(context.Background()) })
	wg.Wait()
	if _, err := s.ActivateVM(c); err == nil || s.Port() != 0 {
		t.Fatal("retired transport resurrected")
	}
}

func TestDeletedIdentityAndPinnedEndpoint(t *testing.T) {
	s := guesttools.NewTransportServer(nil)
	defer s.Close(context.Background())
	old := guesttools.VMConfig{VMName: "mac", PolicyGen: 99, InstanceGen: 80}
	old.SetIntegration(true)
	if _, err := s.ActivateVM(old); err != nil {
		t.Fatal(err)
	}
	s.DeleteVM(old.VMName)
	dir := t.TempDir()
	next, err := Enable(s, dir, "mac")
	if err != nil || next.PolicyGen <= old.PolicyGen {
		t.Fatal("old identity blocked recreation", err)
	}
	if _, err := Publish(s, dir, &next, next, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ActivateVM(old); err == nil {
		t.Fatal("old snapshot replaced recreated VM")
	}
	if !s.Effective(next) {
		t.Fatal("new identity not live")
	}
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	dir = t.TempDir()
	offline, err := guesttools.LoadOrCreateVMConfig(dir, "offline", "", blocker.Addr().(*net.TCPAddr).Port)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Publish(s, dir, &offline, offline, nil, nil); !errors.Is(err, guesttools.ErrEndpointChanged) {
		t.Fatal(err)
	}
	revoked, ok := guesttools.ReadVMConfig(dir)
	if !ok || revoked.Token != "" || !revoked.NeedsReinstall || s.HasVM("offline") || !s.Effective(next) {
		t.Fatal("endpoint conflict was not isolated")
	}
	if _, err := Configure(s, dir, "offline", false, new(true)); !errors.Is(err, guesttools.ErrEndpointChanged) {
		t.Fatal("saved setting bypassed reinstall", err)
	}
	if cfg, err := Enable(s, dir, "offline"); err != nil || cfg.Token == "" || cfg.NeedsReinstall {
		t.Fatal("explicit reconfiguration failed", err)
	}
}

func TestStageProbesAndColdRestartRetiresPreviousInstance(t *testing.T) {
	s := guesttools.NewTransportServer(nil)
	defer s.Close(context.Background())
	dir := t.TempDir()
	blocker, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", guesttools.DefaultPort))
	if err == nil {
		defer blocker.Close()
	}
	c, err := Stage(s, dir, "mac", "", guesttools.DefaultPort)
	if err != nil || c.Port <= 0 || c.Port == guesttools.DefaultPort || c.InstalledPort != c.Port || s.Port() != 0 {
		t.Fatalf("bad offline probe %d: %v", c.Port, err)
	}
	if pending, ok := guesttools.ReadVMConfig(dir); !ok || pending.InstalledPort != 0 {
		t.Fatal("unbuilt image pinned endpoint")
	}
	if err := CommitStage(dir, c); err != nil {
		t.Fatal(err)
	}
	launch := func() {
		t.Helper()
		c, err = PrepareCold(s, dir, c.VMName, "", Port(s), c)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Publish(s, dir, &c, c, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	launch()
	old, _ := s.Instance("mac")
	gen := s.RegistrationGen("mac")
	drop, instance := s.HostDropToken("", "mac"), c.InstanceGen
	refreshed, err := Prepare(s, dir, "mac", "", Port(s), c)
	if err != nil || refreshed.InstanceGen != instance || old.Err() != nil {
		t.Fatal("refresh ended process")
	}
	launch()
	if old.Err() == nil || c.InstanceGen <= instance || drop == "" || drop == s.HostDropToken("", "mac") || s.UnregisterVMIfGen("mac", gen) || !s.Effective(c) {
		t.Fatal("cold start reused process lifetime")
	}
}

func TestConcurrentExitHoldsAndSuccessor(t *testing.T) {
	var r Runtime
	s := guesttools.NewTransportServer(nil)
	defer s.Close(context.Background())
	key := "mac"
	ticket := Observation()
	first, second := r.OnExit(s, key), r.OnExit(s, key)
	first(false)
	first(true)
	if r.CanRestore(ticket, s, key) {
		t.Fatal("one failure released both holds")
	}
	second(false)
	if !r.CanRestore(ticket, s, key) {
		t.Fatal("failed exits invalidated running sample")
	}
	c := guesttools.VMConfig{VMName: key, Token: "old", InstanceGen: 1}
	if _, err := s.ActivateVM(c); err != nil {
		t.Fatal(err)
	}
	end := r.OnExit(s, key)
	s.UnregisterVM(key)
	c.InstanceGen++
	if _, err := s.ActivateVM(c); err != nil {
		t.Fatal(err)
	}
	end(true)
	if !s.HasVM(key) || r.CanRestore(ticket, s, key) {
		t.Fatal("prior exit damaged successor or revived an obsolete sample")
	}
}
