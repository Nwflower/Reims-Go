package qemuadapter

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
	"github.com/Nwflower/reims-go/internal/nativemode/supervisor"
)

func TestJobLauncherNullIO(t *testing.T) {
	const helper = "REIMS_QEMU_STDIO_TEST_CHILD"
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-test.run=^TestJobLauncherNullIO$"}
	if mode := os.Getenv(helper); mode != "" {
		for _, f := range []*os.File{os.Stdin, os.Stdout, os.Stderr} {
			if info, err := f.Stat(); err != nil || info.Mode()&os.ModeCharDevice == 0 {
				t.Fatalf("%s is not a character device: %v", f.Name(), err)
			}
		}
		if _, err := os.Stdin.Read(make([]byte, 1)); err != io.EOF {
			t.Fatalf("stdin: got %v, want EOF", err)
		}
		switch mode {
		case "inherit", "kill":
			t.Setenv(helper, "descendant")
			cmd := exec.Command(exe, args...)
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			if mode == "kill" {
				time.Sleep(time.Minute)
			}
			return
		case "descendant":
			if err := os.WriteFile("ready", nil, 0o600); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Minute) // outlive the direct child until RuntimeJob.Close
			return
		}
		data := make([]byte, 1<<20)
		for _, stream := range []*os.File{os.Stdout, os.Stderr} {
			if n, err := stream.Write(data); err != nil || n != len(data) {
				t.Fatalf("write %s: %d bytes, %v", stream.Name(), n, err)
			}
		}
		return
	}
	for _, mode := range []string{"output", "inherit", "kill"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv(helper, mode)
			checkNullIOProcess(t, exe, args, mode)
		})
	}
}

func checkNullIOProcess(t *testing.T, exe string, args []string, mode string) {
	dir := t.TempDir()
	job, err := prociso.NewRuntimeJob()
	if err != nil {
		t.Fatal(err)
	}
	defer job.Close()
	start := time.Now()
	proc, err := (jobLauncher{job: job}).Launch(context.Background(), exe, args, dir)
	if err != nil {
		t.Fatal(err)
	}
	p := proc.(*prociso.NullIOManagedProcess)
	pid, ct := supervisor.ResolveSpawnedIdentity(p.PID(), proc)
	if pid == 0 || (runtime.GOOS == "windows" && (ct == 0 || ct != p.CreateTime100ns())) {
		t.Fatalf("missing job identity: PID=%d, creation=%d", pid, ct)
	}
	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		code, err := proc.Wait()
		done <- result{code, err}
	}()
	if mode != "output" {
		deadline := time.Now().Add(15 * time.Second)
		for {
			if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("descendant never confirmed inherited null stdio")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if mode == "kill" {
		if runtime.GOOS == "windows" {
			if actual, ok := journal.ProcessCreateTime100ns(pid); !ok || actual != ct {
				t.Fatalf("creation FILETIME=%d, live process=%d", ct, actual)
			}
		}
		killed := make(chan error, 1)
		go func() { killed <- proc.Kill() }()
		select {
		case err := <-killed:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Kill blocked behind Wait")
		}
	}
	select {
	case got := <-done:
		if mode == "kill" && got.code == 0 || mode != "kill" && (got.code != 0 || got.err != nil) {
			t.Fatalf("unexpected child result: %+v", got)
		}
		if code, err := proc.Wait(); code != got.code || err != got.err {
			t.Fatalf("second Wait returned %d, %v; first %+v", code, err, got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Wait blocked on child stdio or an inherited handle")
	}
	t.Logf("child completed in %s", time.Since(start))
}
