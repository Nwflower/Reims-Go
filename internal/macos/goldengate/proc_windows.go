//go:build windows

package goldengate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Nwflower/reims-go/internal/driver"
	"golang.org/x/sys/windows"
)

type ggProcess struct {
	PID     int              `json:"pid"`
	Created windows.Filetime `json:"created"`
}

type externalRuntimeRecord struct {
	PID int `json:"pid"`
}

func ggStartProcess(cmd *exec.Cmd, dir string) (int, error) {
	// Use CREATE_NO_WINDOW without SW_HIDE so QEMU spawns no console while
	// reims-graphics-pci's Vulkan display window can still appear cleanly.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB,
	}
	active := cmd
	if err := active.Start(); err != nil {
		if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return 0, err
		}
		retry := exec.Command(cmd.Path, cmd.Args[1:]...)
		retry.Dir, retry.Env = cmd.Dir, cmd.Env
		retry.Stdin, retry.Stdout, retry.Stderr = cmd.Stdin, cmd.Stdout, cmd.Stderr
		retry.SysProcAttr = &syscall.SysProcAttr{
			CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP,
		}
		if err2 := retry.Start(); err2 != nil {
			return 0, err2
		}
		active = retry
		cmd.SysProcAttr = retry.SysProcAttr
	}
	pid := active.Process.Pid
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	var created windows.Filetime
	if err == nil {
		var exit, kernel, user windows.Filetime
		err = windows.GetProcessTimes(handle, &created, &exit, &kernel, &user)
		windows.CloseHandle(handle)
	}
	if err == nil {
		err = driver.WriteVMRecord(dir, processFile, ggProcess{PID: pid, Created: created})
	}
	if err != nil {
		_ = active.Process.Kill()
		_ = active.Wait()
		return 0, err
	}
	go func() { _ = active.Wait() }()
	return pid, nil
}

func ggLiveProcess(dir string) (ggProcess, error) {
	raw, err := os.ReadFile(filepath.Join(dir, processFile))
	if errors.Is(err, os.ErrNotExist) {
		return ggProcess{}, nil
	}
	if err != nil {
		return ggProcess{}, err
	}
	var proc ggProcess
	if err := json.Unmarshal(raw, &proc); err != nil {
		return ggProcess{}, err
	}
	handle, err := proc.open(0)
	if handle == 0 || err != nil {
		return ggProcess{}, err
	}
	defer windows.CloseHandle(handle)
	return proc, nil
}

func (proc ggProcess) open(extra uint32) (windows.Handle, error) {
	if proc.PID <= 0 || proc.Created == (windows.Filetime{}) {
		return 0, nil
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE|extra, false, uint32(proc.PID))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	state, err := windows.WaitForSingleObject(handle, 0)
	if err != nil || state == windows.WAIT_OBJECT_0 {
		windows.CloseHandle(handle)
		return 0, err
	}
	var created, exit, kernel, user windows.Filetime
	err = windows.GetProcessTimes(handle, &created, &exit, &kernel, &user)
	if err != nil || created != proc.Created {
		windows.CloseHandle(handle)
		return 0, err
	}
	return handle, nil
}

func (proc ggProcess) kill() error {
	handle, err := proc.open(windows.PROCESS_TERMINATE)
	if handle == 0 || err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	return windows.TerminateProcess(handle, 1)
}

// checkExternalRuntimeStopped refuses concurrent access when ReimsManager (or a
// manual launcher) still owns a live qemu-system-x86_64 process on sourceDir.
func checkExternalRuntimeStopped(sourceDir string) error {
	if strings.TrimSpace(sourceDir) == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(sourceDir, "state", "runtime.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var rec externalRuntimeRecord
	if err := json.Unmarshal(raw, &rec); err != nil || rec.PID <= 0 {
		return nil
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(rec.PID))
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(handle)
	state, err := windows.WaitForSingleObject(handle, 0)
	if err != nil || state == windows.WAIT_OBJECT_0 {
		return nil
	}
	var buf [windows.MAX_PATH]uint16
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(handle, 0, &buf[0], &n); err == nil {
		exe := strings.ToLower(filepath.Base(windows.UTF16ToString(buf[:n])))
		if strings.Contains(exe, "qemu") {
			return fmt.Errorf("external ReimsManager QEMU process (PID %d) is still running for %s", rec.PID, sourceDir)
		}
	}
	return nil
}
