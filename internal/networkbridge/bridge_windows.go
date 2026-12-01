//go:build windows

package networkbridge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"github.com/Nwflower/reims-go/internal/networkmsg"
	"golang.org/x/sys/windows"
)

const helperFlag = "--reims-network-helper"

// HandleHelper 在 GUI 初始化前处理提权入口；只执行内嵌的固定网桥操作。
func HandleHelper(args []string) bool {
	if len(args) == 0 || args[0] != helperFlag {
		return false
	}
	if len(args) != 2 || !windows.GetCurrentProcessToken().IsElevated() {
		return true
	}
	data, err := base64.RawURLEncoding.DecodeString(args[1])
	if err != nil {
		return true
	}
	var req Request
	if json.Unmarshal(data, &req) != nil || (req.Action != "inspect" && req.Action != "ensure" && req.Action != "release") || (req.Action != "inspect" && len(req.Owner) != 24) || req.ResultPath == "" {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	report, err := nativeExecute(ctx, req)
	result := Result{Report: report}
	if err != nil {
		result.Error = err.Error()
		result.Failure = networkmsg.Capture(err)
	}
	encoded, _ := json.Marshal(result)
	// 文件由未提权进程在随机目录预先创建，不接受脚本路径或任意可执行命令。
	file, err := os.OpenFile(req.ResultPath, os.O_WRONLY|os.O_TRUNC, 0)
	if err == nil {
		_, _ = file.Write(encoded)
		_ = file.Close()
	}
	return true
}

type shellExecuteInfo struct {
	Size       uint32
	Mask       uint32
	Window     uintptr
	Verb       *uint16
	File       *uint16
	Parameters *uint16
	Directory  *uint16
	Show       int32
	Instance   uintptr
	IDList     uintptr
	Class      *uint16
	ClassKey   uintptr
	HotKey     uint32
	Icon       uintptr
	Process    windows.Handle
}

func run(ctx context.Context, req Request, elevated bool) (Report, error) {
	if !elevated || windows.GetCurrentProcessToken().IsElevated() {
		return nativeExecute(ctx, req)
	}
	path, err := os.Executable()
	if err != nil {
		return Report{}, err
	}
	return runElevated(ctx, req, path)
}

func runElevated(ctx context.Context, req Request, path string) (Report, error) {
	dir, err := os.MkdirTemp("", "reims-network-")
	if err != nil {
		return Report{}, err
	}
	defer os.RemoveAll(dir)
	req.ResultPath = filepath.Join(dir, "result.json")
	if err := os.WriteFile(req.ResultPath, nil, 0o600); err != nil {
		return Report{}, err
	}
	data, _ := json.Marshal(req)
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(path)
	params, _ := windows.UTF16PtrFromString(helperFlag + " " + base64.RawURLEncoding.EncodeToString(data))
	info := shellExecuteInfo{Mask: 0x40, Verb: verb, File: file, Parameters: params, Show: 0}
	info.Size = uint32(unsafe.Sizeof(info))
	proc := windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW")
	ok, _, callErr := proc.Call(uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		return Report{}, networkmsg.Error("uac_denied", callErr)
	}
	defer windows.CloseHandle(info.Process)
	for {
		wait, err := windows.WaitForSingleObject(info.Process, 200)
		if err != nil {
			return Report{}, err
		}
		if wait == windows.WAIT_OBJECT_0 {
			break
		}
		if ctx.Err() != nil {
			// 等待 helper 自身完成或回滚，避免后台仍在修改网络时用户再次操作。
			_, _ = windows.WaitForSingleObject(info.Process, 250000)
			return Report{}, networkmsg.Error("helper_timeout", nil)
		}
	}
	raw, err := os.ReadFile(req.ResultPath)
	if err != nil {
		return Report{}, err
	}
	var result Result
	if json.Unmarshal(raw, &result) != nil {
		return Report{}, networkmsg.Error("helper_result", nil)
	}
	if result.Failure != nil {
		return result.Report, result.Failure.Restore()
	}
	if result.Error != "" {
		return result.Report, fmt.Errorf("%s", result.Error)
	}
	return result.Report, nil
}
