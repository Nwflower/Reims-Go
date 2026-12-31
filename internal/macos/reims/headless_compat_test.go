package reims

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/pkg/helpprobe"
)

func TestAdvertisesNativeWiFi(t *testing.T) {
	for _, tc := range []struct {
		output string
		want   bool
	}{
		{"reims-wlan options:\r\n  radio=<str>            - The host's own Wi-Fi: native-wifi\r\n", true},
		{"reims-wlan.radio=native-wifi\n", true},
		{"other.radio=native-wifi\n", false},
		{"reims-wlan.radio=native-wifi-disabled\n", false},
		{"radio=<str> - User network backend\n", false},
	} {
		if got := advertisesNativeWiFi(tc.output); got != tc.want {
			t.Errorf("advertisesNativeWiFi(%q) = %t, want %t", tc.output, got, tc.want)
		}
	}
}

func TestHostBluetoothHelpProbeCachesAndHonorsCancellation(t *testing.T) {
	c, dir := headlessTestClient(t, "")
	probe := helpprobe.New("bluetooth", "scan", host.RunHidden)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := probe.CheckContext(ctx, c.Binary, c.Env); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled probe returned %v", err)
	}
	for range 2 {
		if ok, err := probe.CheckContext(t.Context(), c.Binary, c.Env); !ok || err != nil {
			t.Fatalf("probe = %t, %v", ok, err)
		}
	}
	calls, err := os.ReadFile(filepath.Join(dir, "commands"))
	if err != nil || string(calls) != "bluetooth\t--help\n" {
		t.Fatalf("cached probe calls = %q, err = %v", calls, err)
	}
}

func headlessTestClient(t *testing.T, helpMode string) (Client, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	resetHelpCache(t, &startHeadlessProbe, "start", "--headless")
	dir := t.TempDir()
	return Client{
		Binary: exe,
		Locale: i18n.EnUS,
		Env: append(os.Environ(),
			"REIMS_TEST_CTL_DIR="+dir,
			"REIMS_TEST_CTL_HEADLESS_HELP="+helpMode,
		),
	}, dir
}

func TestReimsCTLSupportsStartHeadless(t *testing.T) {
	for _, path := range []string{"", filepath.Join(t.TempDir(), "missing.exe")} {
		if _, err := startHeadlessProbe.Check(path, nil); !os.IsNotExist(err) {
			t.Errorf("probe error for %q = %v, want file not found", path, err)
		}
		if ReimsCTLSupportsStartHeadless(path, nil) {
			t.Errorf("probe for %q unexpectedly reported true", path)
		}
	}
	for _, tc := range []struct {
		mode string
		want bool
	}{
		{mode: "stdout", want: true},
		{mode: "stderr", want: true},
		{mode: "absent", want: false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			c, dir := headlessTestClient(t, tc.mode)
			if got := ReimsCTLSupportsStartHeadless(c.Binary, c.Env); got != tc.want {
				t.Fatalf("probe = %t, want %t", got, tc.want)
			}
			if got := c.SupportsStartHeadless(); got != tc.want {
				t.Fatalf("cached probe = %t, want %t", got, tc.want)
			}
			calls, err := os.ReadFile(filepath.Join(dir, "commands"))
			if err != nil || string(calls) != "start\t--help\n" {
				t.Fatalf("cached probe calls = %q, err = %v", calls, err)
			}
		})
	}
	t.Run("error", func(t *testing.T) {
		c, dir := headlessTestClient(t, "error")
		if c.SupportsStartHeadless() {
			t.Fatal("failed probe must return false")
		}
		if !ReimsCTLSupportsStartHeadless(c.Binary, append(c.Env, "REIMS_TEST_CTL_HEADLESS_HELP=stdout")) {
			t.Fatal("successful retry did not detect support")
		}
		if !c.SupportsStartHeadless() {
			t.Fatal("successful retry was not cached")
		}
		calls, err := os.ReadFile(filepath.Join(dir, "commands"))
		if err != nil || string(calls) != "start\t--help\nstart\t--help\n" {
			t.Fatalf("probe calls = %q, err = %v", calls, err)
		}
	})
}

func TestProbeReimsCTLSupportsStartHeadlessConcurrent(t *testing.T) {
	c, dir := headlessTestClient(t, "slow-stdout")
	const callers = 16
	start := make(chan struct{})
	results := make(chan bool, callers)
	var ready sync.WaitGroup
	ready.Add(callers)
	for range callers {
		go func() {
			ready.Done()
			<-start
			results <- c.SupportsStartHeadless()
		}()
	}
	ready.Wait()
	close(start)
	for range callers {
		if !<-results {
			t.Error("concurrent probe did not report support")
		}
	}
	calls, err := os.ReadFile(filepath.Join(dir, "commands"))
	if err != nil || string(calls) != "start\t--help\n" {
		t.Fatalf("probe calls = %q, err = %v, want one help call", calls, err)
	}
}

func TestStartWithOptionsHeadless(t *testing.T) {
	t.Run("supported passes --headless", func(t *testing.T) {
		c, dir := headlessTestClient(t, "stdout")
		if err := c.StartWithCompatOptions(t.Context(), "test", CompatOptions{StartOpts: StartOpts{Headless: true}}, nil, nil, nil); err != nil {
			t.Fatalf("StartWithCompatOptions headless failed: %v", err)
		}
		calls, err := os.ReadFile(filepath.Join(dir, "commands"))
		if err != nil || string(calls) != "start\t--help\nshow\ttest\nstart\t--headless\ttest\n" {
			t.Fatalf("commands = %q, err = %v", calls, err)
		}
	})

	t.Run("unsupported runtime returns coded error without starting", func(t *testing.T) {
		c, dir := headlessTestClient(t, "absent")
		err := c.StartWithCompatOptions(t.Context(), "test", CompatOptions{StartOpts: StartOpts{Headless: true}}, nil, nil, nil)
		if err == nil {
			t.Fatal("expected error for runtime without --headless")
		}
		var coded *i18n.CodedError
		if !errors.As(err, &coded) || coded.Code != "E_HEADLESS_UNSUPPORTED_RUNTIME" {
			t.Fatalf("err = %v, want coded E_HEADLESS_UNSUPPORTED_RUNTIME", err)
		}
		calls, readErr := os.ReadFile(filepath.Join(dir, "commands"))
		if readErr != nil || string(calls) != "start\t--help\n" {
			t.Fatalf("commands = %q, err = %v, want only help probe", calls, readErr)
		}
	})
}

func TestParseShowHeadlessState(t *testing.T) {
	headlessSample := "m0\n  state  running headless (pid 22032), with no window: reims-ctl view m0 shows its screen\n"
	d := ParseShow("m0", headlessSample)
	if d.State != "running" || !d.Headless {
		t.Fatalf("parsed headless detail = %+v, want running headless", d)
	}
	windowedSample := "m0\n  state  running (pid 22032)\n"
	d = ParseShow("m0", windowedSample)
	if d.State != "running" || d.Headless {
		t.Fatalf("parsed windowed detail = %+v, want running non-headless", d)
	}
}
