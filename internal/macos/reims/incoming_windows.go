package reims

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/Nwflower/reims-go/internal/vmstart"
	"golang.org/x/sys/windows"
)

// ControlSockets also covers earlier ctl releases that used the VM name
// rather than its canonical directory for long paths.
func ControlSockets(dir, name, tmp string) []string {
	own := qmp.SocketPath(dir)
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(canonicalSocketDir(dir)))
	outside := filepath.Join(tmp, "reims-ctl", fmt.Sprintf("%016x.qmp", hash.Sum64()))
	legacy := qmp.SocketPathForVM(dir, name, tmp)
	if len(own) >= 100 {
		return slices.Compact([]string{outside, legacy, own})
	}
	return []string{own, outside}
}

func (c *Client) SnapshotEndpoint(d VMDetail, pid uint32) (qmp.VMEndpoint, error) {
	if d.QMPSocket != "" {
		return endpoint(d.QMPSocket, pid)
	}
	for _, path := range ControlSockets(d.Directory, d.Name, c.tempDir) {
		if _, err := os.Lstat(path); err == nil {
			return endpoint(path, pid)
		}
	}
	return qmp.VMEndpoint{}, fmt.Errorf("QMP socket for %s not found", d.Name)
}

type incomingReceipt struct {
	PID    uint32 `json:"pid"`
	Socket string `json:"socket"`
}

// StartIncoming runs only under the disk lock, after the final seal check.
func (c *Client) StartIncoming(ctx context.Context, d VMDetail, launchArgs string, support IncomingSupport, files SuspendFiles, stdout, stderr io.Writer) (*IncomingVM, error) {
	registry, err := pinConfig(filepath.Join(c.registryDir, "vms.toml"))
	if err != nil {
		return nil, err
	}
	defer registry.Close()
	vms, err := readRegisteredVMs(c.registryDir)
	if err != nil {
		return nil, err
	}
	registered, err := os.Stat(findRegisteredVM(vms, d.Name).Directory)
	if err != nil {
		return nil, err
	}
	locked, err := os.Stat(d.Directory)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(registered, locked) {
		return nil, fmt.Errorf("VM registration changed before resume")
	}

	args := []string{"start", d.Name}
	if vmstart.Headless(ctx) {
		args = append(args, "--headless")
	}
	digest := files.ConfigHash
	if support.OneShot {
		args = append(args, "--incoming")
		if launchArgs != d.ExtraArgs {
			args = append(args, "--extra-args="+launchArgs)
		}
	} else {
		digest, err = stageLegacyConfig(d.Directory, launchArgs, digest)
		if err != nil {
			return nil, err
		}
	}
	var receipt bytes.Buffer
	if support.Checked {
		args = append(args, "--incoming-json", "--expected-config-sha256="+digest, "--expected-vm-dir="+d.Directory)
		stdout = &receipt
	}

	cmd := exec.CommandContext(ctx, c.Binary, args...)
	host.HideConsole(cmd)
	cmd.Env, cmd.Stdout, cmd.Stderr = c.Env, stdout, stderr
	// Release the read pin before rolling back a legacy launch.
	vm, err := func() (*IncomingVM, error) {
		path := filepath.Join(d.Directory, "vm.toml")
		pin, err := pinConfig(path)
		if err != nil {
			return nil, err
		}
		defer pin.Close()
		sum, err := suspendConfigHash(d.Directory)
		if err != nil {
			return nil, err
		}
		if sum != digest {
			return nil, fmt.Errorf("VM configuration changed before resume")
		}
		return c.runIncoming(cmd, d, &receipt, support.Checked)
	}()
	if support.OneShot {
		return vm, err
	}
	restoreErr := restoreLegacyConfig(d.Directory)
	if restoreErr == nil {
		return vm, err
	}
	if vm == nil {
		return nil, errors.Join(err, restoreErr)
	}
	defer vm.Close()
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	return nil, errors.Join(restoreErr, vm.Quit(cleanup, restoreErr))
}

// Deny replacement and writing while ctl resolves the registry and parses vm.toml.
func pinConfig(path string) (*os.File, error) {
	name, err := windowsDiskPath(path)
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "pin", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}

// MoveFile never replaces a third-party edit that won the race for the destination.
func moveConfig(from, to string) error {
	a, err := windowsDiskPath(from)
	if err != nil {
		return err
	}
	b, err := windowsDiskPath(to)
	if err != nil {
		return err
	}
	return windows.MoveFile(a, b)
}

func removeTemporaryConfig(path, expected string) error {
	name, err := windowsDiskPath(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.DELETE, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(h), path)
	defer f.Close()
	raw, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", sha256.Sum256(raw)) != expected {
		return fmt.Errorf("temporary configuration was edited")
	}
	// Delete the handle we just verified. A path-based delete can take a replacement.
	remove := byte(1)
	return windows.SetFileInformationByHandle(h, windows.FileDispositionInfo, &remove, 1)
}

func canonicalSocketDir(dir string) string {
	f, err := os.Open(dir)
	if err != nil {
		return dir
	}
	defer f.Close()
	var path [32768]uint16
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &path[0], uint32(len(path)), 0)
	if err != nil || n >= uint32(len(path)) {
		return dir
	}
	return windows.UTF16ToString(path[:n])
}

func endpoint(socket string, pid uint32) (qmp.VMEndpoint, error) {
	created, ok := host.ProcessCreateTime(pid)
	if !ok {
		return qmp.VMEndpoint{}, fmt.Errorf("QEMU %d exited before QMP connection", pid)
	}
	return qmp.VMEndpoint{Socket: socket, Verify: func(conn net.Conn) error {
		peer, err := host.UnixPeerPID(conn.(*net.UnixConn))
		if err != nil {
			return err
		}
		if current, ok := host.ProcessCreateTime(peer); peer != pid || !ok || current != created {
			return fmt.Errorf("QMP endpoint changed: expected QEMU %d, got %d", pid, peer)
		}
		return nil
	}}, nil
}

func (c *Client) runIncoming(cmd *exec.Cmd, d VMDetail, output *bytes.Buffer, checked bool) (*IncomingVM, error) {
	job, err := plugin.RunVMStarter(cmd)
	if job == nil {
		return nil, err
	}
	defer job.Close()
	// No migration command has been sent. This launcher's private job also
	// covers cancellation between CreateProcess and the first PID/QMP reply.
	abort := func(cause error) (*IncomingVM, error) {
		if err := job.Terminate(); err != nil {
			return nil, errors.Join(cause, fmt.Errorf("terminate incoming job: %w", err))
		}
		select {
		case <-job.Done():
			return nil, cause
		case <-time.After(20 * time.Second):
			return nil, errors.Join(cause, fmt.Errorf("incoming processes still active: %v", job.PIDs()))
		}
	}
	if err != nil {
		return abort(err)
	}
	record, err := os.ReadFile(filepath.Join(d.Directory, "qemu.pid"))
	if err != nil {
		return abort(err)
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(record)), 10, 32)
	if err != nil {
		return abort(err)
	}
	pid := uint32(n)
	if checked {
		var receipt incomingReceipt
		if err := json.Unmarshal(output.Bytes(), &receipt); err != nil {
			return abort(err)
		}
		if receipt.PID != pid || receipt.Socket == "" {
			return abort(fmt.Errorf("incoming receipt does not match QEMU %d", pid))
		}
		d.QMPSocket = receipt.Socket
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return abort(err)
	}
	failed := func(err error) (*IncomingVM, error) {
		windows.CloseHandle(handle)
		return abort(err)
	}
	if !slices.Contains(job.PIDs(), pid) {
		return failed(fmt.Errorf("QEMU %d does not belong to this incoming launch", pid))
	}
	var image [32768]uint16
	size := uint32(len(image))
	if err := windows.QueryFullProcessImageName(handle, 0, &image[0], &size); err != nil {
		return failed(err)
	}
	actual, err := os.Stat(windows.UTF16ToString(image[:size]))
	if err != nil {
		return failed(err)
	}
	expected, err := os.Stat(c.qemuPath)
	if err != nil {
		return failed(err)
	}
	if !os.SameFile(actual, expected) {
		return failed(fmt.Errorf("unexpected executable for QEMU %d", pid))
	}
	target, err := c.SnapshotEndpoint(d, pid)
	if err != nil {
		return failed(err)
	}
	return &IncomingVM{
		Target: target, PID: pid,
		Close: func() { windows.CloseHandle(handle) },
		wait:  func(ctx context.Context) error { return host.WaitProcessExit(ctx, pid, "") },
	}, nil
}

// FileProcessIdsUsingFileInformation queries the file object, not the path
// QEMU printed. An intervening rename or junction swap cannot pass by name.
func (s SuspendFiles) VerifyOpenMedia(pid uint32) error {
	for _, expected := range s.media {
		if err := expected.verifyOpen(pid); err != nil {
			return fmt.Errorf("check QEMU %d media %s: %w", pid, expected.Path, err)
		}
	}
	return nil
}

func (m mediaFingerprint) verifyOpen(pid uint32) error {
	path, err := windowsDiskPath(m.Path)
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(path, windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	if uint64(info.VolumeSerialNumber) != m.Volume || uint64(info.FileIndexHigh)<<32|uint64(info.FileIndexLow) != m.FileID {
		return fmt.Errorf("file identity changed")
	}
	const fileProcessIDsUsingFileInformation = 47
	var status windows.IO_STATUS_BLOCK
	for size := 64; ; size *= 2 {
		data := make([]uintptr, size)
		err := windows.NtQueryInformationFile(handle, &status, (*byte)(unsafe.Pointer(&data[0])), uint32(len(data))*uint32(unsafe.Sizeof(data[0])), fileProcessIDsUsingFileInformation)
		if errors.Is(err, windows.STATUS_INFO_LENGTH_MISMATCH) || errors.Is(err, windows.STATUS_BUFFER_OVERFLOW) {
			continue
		}
		if err != nil {
			return err
		}
		if !slices.Contains(data[1:1+uint32(data[0])], uintptr(pid)) {
			return fmt.Errorf("sealed file is not open in QEMU")
		}
		return nil
	}
}
