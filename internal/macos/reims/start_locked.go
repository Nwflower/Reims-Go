package reims

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

var lockedStartPIDTimeout = 20 * time.Second

func (c *Client) startLockedOpenCore(ctx context.Context, detail VMDetail, stdout, stderr io.Writer) error {
	if strings.EqualFold(detail.State, "running") {
		return fmt.Errorf("%s is already running", detail.Name)
	}
	if detail.Directory == "" {
		return fmt.Errorf("missing VM directory for %s", detail.Name)
	}

	var script bytes.Buffer
	if err := c.run(ctx, &script, stderr, "command", detail.Name); err != nil {
		return fmt.Errorf("reims-ctl command %s: %w", detail.Name, err)
	}
	argv, setEnv, unsetEnv, err := ParseCommandScript(script.String())
	if err != nil {
		return err
	}

	env := c.Env
	if len(env) == 0 {
		env = os.Environ()
	}
	pidfile := filepath.Join(detail.Directory, "qemu.pid")
	sockets := []string{filepath.Join(detail.Directory, "qmp.sock")}
	var hasPIDFile bool
	for i := 1; i+1 < len(argv); i++ {
		flag := argv[i]
		if strings.HasPrefix(flag, "--") {
			flag = flag[1:]
		}
		switch flag {
		case "-pidfile":
			i++
			pidfile, hasPIDFile = argv[i], true
		case "-qmp":
			i++
			if option, ok := strings.CutPrefix(argv[i], "unix:"); ok {
				socket := strings.ReplaceAll(splitDonorOptions(option)[0], ",,", ",")
				if !slices.ContainsFunc(sockets, func(path string) bool { return sameDonorPath(path, socket) }) {
					sockets = append(sockets, socket)
				}
			}
		case "-serial":
			i++
			if path, ok := strings.CutPrefix(argv[i], "file:"); ok {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					return err
				}
			}
		}
	}
	stalePaths := append(sockets, pidfile)
	for _, path := range stalePaths {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	logDir := filepath.Join(detail.Directory, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return err
	}
	logPath := filepath.Join(logDir, "qemu.log")
	rotatedLogPath := filepath.Join(logDir, "qemu.1.log")
	_ = os.Remove(rotatedLogPath)
	_ = os.Rename(logPath, rotatedLogPath)
	logFile, err := os.Create(logPath)
	if err != nil {
		return err
	}

	// QEMU outlives the startup context once it is ready.
	cmd := exec.Command(argv[0], argv[1:]...)
	configureDetachedGUICmd(cmd)
	cmd.Env, cmd.Stdout, cmd.Stderr = ApplyEnvChanges(env, setEnv, unsetEnv), logFile, logFile
	if err := ctx.Err(); err != nil {
		logFile.Close()
		return err
	}
	err = cmd.Start()
	logFile.Close()
	if err != nil {
		return fmt.Errorf("start QEMU for %s: %w", detail.Name, err)
	}

	exitCh := make(chan error, 1)
	go func() { exitCh <- cmd.Wait() }()
	stopQEMU := func() {
		_ = cmd.Process.Kill()
		<-exitCh
		for _, path := range stalePaths {
			_ = os.Remove(path)
		}
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	timeout := 300 * time.Millisecond
	if hasPIDFile {
		timeout = lockedStartPIDTimeout
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	pid := strconv.Itoa(cmd.Process.Pid)
	pidfileReady := func() bool {
		data, err := os.ReadFile(pidfile)
		return err == nil && strings.TrimSpace(string(data)) == pid
	}
	var exited, ready bool
wait:
	for {
		select {
		case err = <-exitCh:
			exited = true
			break wait
		case <-ctx.Done():
			stopQEMU()
			return ctx.Err()
		case <-deadline.C:
			ready = !hasPIDFile || pidfileReady()
			break wait
		case <-ticker.C:
			if hasPIDFile && pidfileReady() {
				ready = true
				break wait
			}
		}
	}
	if !exited {
		select {
		case err = <-exitCh:
			exited = true
		default:
		}
	}
	if !exited && !ready {
		stopQEMU()
	}
	if exited || !ready {
		if stderr != nil {
			if log, openErr := os.Open(logPath); openErr == nil {
				_, _ = io.Copy(stderr, io.LimitReader(log, 64<<10))
				log.Close()
			}
		}
		if !exited {
			return fmt.Errorf("QEMU for %s did not write pidfile within %s", detail.Name, timeout)
		}
		if err == nil {
			return fmt.Errorf("QEMU for %s exited during startup", detail.Name)
		}
		return fmt.Errorf("QEMU for %s exited during startup: %w", detail.Name, err)
	}
	if stdout != nil {
		fmt.Fprintf(stdout, "Started %s (QEMU PID %s)\n", detail.Name, pid)
	}
	return nil
}
