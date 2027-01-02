//go:build windows

package overlay

import (
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

const (
	wmHotKey        = 0x0312
	wmQuitHostHK    = 0x0012
	pmNoRemoveHK    = 0x0000
	hostHotkeyIDMin = 0x4100
)

var (
	procRegisterHotKeyOvl    = user32Ovl.NewProc("RegisterHotKey")
	procUnregisterHotKeyOvl  = user32Ovl.NewProc("UnregisterHotKey")
	procPostThreadMsgWOvl    = user32Ovl.NewProc("PostThreadMessageW")
	procPeekMessageWOvl      = user32Ovl.NewProc("PeekMessageW")
	procGetCurrentThreadIDOv = kernel32Ovl.NewProc("GetCurrentThreadId")
	hostHotkeySeq            atomic.Int32
)

// HostExitHotkey owns a dedicated Win32 message-loop thread registered with
// RegisterHotKey(MOD_NOREPEAT) as a kernel-level fallback exit hotkey channel
// alongside engine input.hotkey events.
type HostExitHotkey struct {
	chord     string
	threadID  uintptr
	done      chan struct{}
	closeOnce sync.Once
}

// StartHostExitHotkey registers chord globally via Win32 RegisterHotKey on a
// dedicated LockOSThread message loop. Returns an error if the chord is invalid
// or already claimed by another application.
func StartHostExitHotkey(chord string, onTrigger func(HotkeyChannel)) (*HostExitHotkey, error) {
	mods, vk, err := ParseHotkeyChord(chord)
	if err != nil {
		return nil, err
	}
	hkID := uintptr(hostHotkeyIDMin + (hostHotkeySeq.Add(1) & 0x0FFF))
	h := &HostExitHotkey{
		chord: chord,
		done:  make(chan struct{}),
	}
	ready := make(chan error, 1)
	go func() {
		defer close(h.done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		tid, _, _ := procGetCurrentThreadIDOv.Call()
		h.threadID = tid
		// Ensure the thread message queue exists before PostThreadMessageW can run.
		var msg ovlMsg
		_, _, _ = procPeekMessageWOvl.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, pmNoRemoveHK)

		r, _, callErr := procRegisterHotKeyOvl.Call(0, hkID, uintptr(mods), uintptr(vk))
		if r == 0 {
			ready <- fmt.Errorf("RegisterHotKey(%q): %w", chord, callErr)
			return
		}
		defer func() {
			_, _, _ = procUnregisterHotKeyOvl.Call(0, hkID)
		}()
		ready <- nil

		for {
			gm, _, _ := procGetMessageWOvl.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
			if int32(gm) <= 0 {
				return
			}
			if msg.Message == wmHotKey && msg.WParam == hkID && onTrigger != nil {
				go onTrigger(ChannelRegisterHotKey)
			}
		}
	}()
	if err := <-ready; err != nil {
		<-h.done
		return nil, err
	}
	return h, nil
}

// Close unregisters the host hotkey and waits boundedly for its OS thread to
// exit, retrying PostThreadMessageW on transient failure so Close never hangs
// indefinitely (P2-1).
func (h *HostExitHotkey) Close() {
	if h == nil {
		return
	}
	h.closeOnce.Do(func() {
		if h.threadID != 0 {
			for i := 0; i < 20; i++ {
				select {
				case <-h.done:
					return
				default:
				}
				r, _, _ := procPostThreadMsgWOvl.Call(h.threadID, wmQuitHostHK, 0, 0)
				if r != 0 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		select {
		case <-h.done:
		case <-time.After(2 * time.Second):
		}
	})
}
