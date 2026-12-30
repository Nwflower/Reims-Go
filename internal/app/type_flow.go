package app

// "Paste as keystrokes": type the host's clipboard (or a given text) into a
// running VM as US-layout key presses over its QMP socket. QEMU here has no
// clipboard channel to the guest (no qemu-vdagent chardev in the runtime, and
// macOS has no agent for one), so typing is how text gets in with no network,
// Recovery included.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/guesttools"
	"github.com/Nwflower/reims-go/internal/qmp"
	"github.com/Nwflower/reims-go/internal/service/vmuse"
)

type remoteTextItem struct {
	vmDir string
	text  string
}

// typingState holds the VMs being typed into: QMP's socket serves one client, and
// two jobs at once would interleave their keys. Remote IME phrases use a
// per-VM FIFO queue so rapid continuous typing never drops characters while a
// previous paste is settling. Zero-value safe (maps are lazily initialized).
type typingState struct {
	calls        vmuse.Calls
	mu           sync.Mutex
	busy         map[string]bool
	lastHintAt   map[string]time.Time
	remoteQueues map[string]chan remoteTextItem
	closing      map[string]bool
}

// ErrNotTypeable is what the UI matches to show its own message.
var ErrNotTypeable = errors.New("not typeable")

func isControlOnlyText(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r != '\n' && r != '\t' {
			return false
		}
	}
	return true
}

func hasNonASCII(s string) bool {
	for _, r := range s {
		if r > 0x7E {
			return true
		}
	}
	return false
}

// TypeText sends text into a running VM and returns how many characters were
// sent. When Guest Tools is connected, arbitrary UTF-8 (including Chinese and
// emoji) is injected via the Guest Tools bridge + QMP Command+V; otherwise pure
// US-ASCII falls back to direct QMP USB keyboard strokes (works in Recovery and
// at the Login Window). Two VMs with the same name under different drivers never
// share a typing job.
func (a *App) TypeText(driverID, name, text string) (int, error) {
	return a.injectTextIntoVMForDriver(context.Background(), driverID, name, "", text, false, false)
}

func (a *App) injectTextIntoVM(name, knownDir, text string, fromRemoteIME bool) (int, error) {
	return a.injectTextIntoVMWithLogging(name, knownDir, text, fromRemoteIME, false)
}

func (a *App) injectTextIntoVMWithLogging(name, knownDir, text string, fromRemoteIME, suppressLogs bool) (int, error) {
	return a.injectTextIntoVMForDriver(context.Background(), "", name, knownDir, text, fromRemoteIME, suppressLogs)
}

func (a *App) injectTextIntoVMForDriver(request context.Context, driverID, name, knownDir, text string, fromRemoteIME, suppressLogs bool) (int, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	if text == "" {
		return 0, errors.New("nothing to type")
	}

	canonicalID := driver.CanonicalDriverID(driverID)
	if canonicalID == "" {
		canonicalID = driver.BuiltinReimsMacOSDriverID
	}
	isMacOS := canonicalID == driver.BuiltinReimsMacOSDriverID
	key := vmKeyForDriver(driverID, name)
	a.vm.typing.mu.Lock()
	if a.vm.typing.busy[key] {
		a.vm.typing.mu.Unlock()
		return 0, fmt.Errorf("%s is already being typed into", name)
	}
	if a.vm.typing.busy == nil {
		a.vm.typing.busy = make(map[string]bool)
	}
	a.vm.typing.busy[key] = true
	a.vm.typing.mu.Unlock()
	defer func() {
		a.vm.typing.mu.Lock()
		delete(a.vm.typing.busy, key)
		a.vm.typing.mu.Unlock()
	}()

	ctx, cancelRequest := context.WithCancel(request)
	defer cancelRequest()
	defer context.AfterFunc(a.baseCtx(), cancelRequest)()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	vmDir := knownDir
	pasteCombo := ""
	allowGuestTools := isMacOS
	if isMacOS {
		if vmDir == "" {
			if _, running := a.currentVMPID(ctx, name); !running {
				return 0, fmt.Errorf("%s is not running", name)
			}
			d, err := a.GetVMDetail(name)
			if err != nil {
				return 0, err
			}
			vmDir = d.Directory
		}
		pasteCombo = "" // the console falls back to Command+V
	} else {
		vm, err := a.resolveVMInfoContext(ctx, driverID, name)
		if err != nil {
			return 0, err
		}
		if vm.State != "running" {
			return 0, fmt.Errorf("%s is not running", name)
		}
		route, err := a.resolveConsoleRoute(vm)
		if err != nil {
			return 0, fmt.Errorf("typing is not available for %s: %w", name, err)
		}
		canonicalID = driver.CanonicalDriverID(vm.DriverID)
		if route.kind == consoleRouteDriver {
			// The driver serves its own console and types for itself.
			n, err := route.console.ConsoleType(ctx, vm.Name, text)
			if err != nil {
				if !suppressLogs {
					a.emitVMLogForDriver(canonicalID, name, fmt.Sprintf("Typing through the driver console stopped: %v", err))
				}
				return n, err
			}
			if !fromRemoteIME && !suppressLogs {
				a.emitVMLogForDriver(canonicalID, name, fmt.Sprintf("Typed %d characters into %s.", n, name))
			}
			return n, nil
		}
		if vmDir == "" {
			vmDir = vm.Directory
		}
		allowGuestTools = driver.HasCapability(vm.Capabilities, driver.CapGuestTools)
		if md, ok := a.driverFor(vm).(driver.DriverMetadata); ok {
			pasteCombo = md.PasteCombo()
		}
	}
	computerUse := a.computerUseInternalService()

	// Prefer Guest Tools Unicode injection for:
	//  - any non-ASCII (Chinese, CJK punctuation, emoji), OR
	//  - remote IME text (unless it's a bare Enter/Tab control key, which must
	//    press the physical key so forms/terminals submit properly).
	wantGuestPaste := allowGuestTools && !isControlOnlyText(text) && (hasNonASCII(text) || fromRemoteIME)
	if allowGuestTools && !wantGuestPaste && !isControlOnlyText(text) && utf8.RuneCountInString(text) > 16 {
		// Long ASCII text is also much faster and immune to guest Chinese IME
		// interception when Guest Tools is connected.
		wantGuestPaste = true
	}

	if wantGuestPaste {
		a.mu.Lock()
		srv := a.guestTools
		a.mu.Unlock()
		if srv != nil {
			pasteCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
			mode, err := srv.InjectText(pasteCtx, driver.NewVMRef(canonicalID, name).Key(), text, func(c context.Context) error {
				return computerUse.SendPasteShortcutCombo(c, vmDir, pasteCombo)
			})
			cancel()
			if err == nil {
				n := utf8.RuneCountInString(text)
				if !fromRemoteIME && !suppressLogs {
					a.emitVMLogForDriver(canonicalID, name, fmt.Sprintf("Injected %d character(s) into %s via Guest Tools (%s) + paste shortcut.", n, name, mode))
				}
				return n, nil
			}
			if !suppressLogs && !errors.Is(err, guesttools.ErrGuestToolsNotConnected) {
				a.emitVMLogForDriver(canonicalID, name, fmt.Sprintf("Guest Tools text injection (%s) failed: %v", mode, err))
			}
		}
	}

	// Fallback (or bare Enter/Tab / Recovery / Login screen): QMP US keystrokes.
	n, err := computerUse.TypeText(ctx, vmDir, text, nil)
	var ue *qmp.UntypeableError
	if errors.As(err, &ue) {
		if fromRemoteIME {
			a.vm.typing.mu.Lock()
			last := a.vm.typing.lastHintAt[key]
			shouldLog := time.Since(last) > 15*time.Second
			if shouldLog {
				if a.vm.typing.lastHintAt == nil {
					a.vm.typing.lastHintAt = make(map[string]time.Time)
				}
				a.vm.typing.lastHintAt[key] = time.Now()
			}
			a.vm.typing.mu.Unlock()
			if shouldLog && !suppressLogs {
				a.emitVMLogForDriver(canonicalID, name, "Remote IME Unicode text received, but Guest Tools is not connected in macOS yet (install Guest Tools to enable Chinese/Unicode remote input).")
			}
		} else if !suppressLogs {
			a.emitVMLogForDriver(canonicalID, name, "Paste as keystrokes refused: "+ue.Error())
		}
		return 0, fmt.Errorf("%w: %s", ErrNotTypeable, ue.Error())
	}
	if err != nil {
		if !suppressLogs {
			a.emitVMLogForDriver(canonicalID, name, fmt.Sprintf("Paste as keystrokes stopped after %d keys: %v", n, err))
		}
		return n, err
	}
	if !fromRemoteIME && !suppressLogs {
		a.emitVMLogForDriver(canonicalID, name, fmt.Sprintf("Typed %d keys into %s.", n, name))
	}
	return n, nil
}

// injectRemoteText queues text asynchronously from the Windows VK_PACKET hook
// or the reims-vgpu-window WM_CHAR bridge (/v1/host-text) onto a per-VM FIFO
// worker so rapid IME bursts are delivered strictly in order without drops.
func (a *App) injectRemoteText(vmName, vmDir, text string) {
	a.injectRemoteTextRef(vmKey(vmName), vmName, vmDir, text)
}

func (a *App) injectRemoteTextRef(key, vmName, vmDir, text string) {
	if vmName == "" || text == "" {
		return
	}
	a.vm.typing.mu.Lock()
	ch, ok := a.vm.typing.remoteQueues[key]
	if !ok {
		ch = make(chan remoteTextItem, 32)
		if a.vm.typing.remoteQueues == nil {
			a.vm.typing.remoteQueues = make(map[string]chan remoteTextItem)
		}
		a.vm.typing.remoteQueues[key] = ch
		go a.runRemoteTextQueue(key, vmName, ch)
	}
	if a.vm.typing.closing[key] {
		a.vm.typing.mu.Unlock()
		return
	}
	// releaseVMTyping closes ch under this lock. Keep the nonblocking send
	// inside the same critical section as the closing check.
	select {
	case ch <- remoteTextItem{vmDir: vmDir, text: text}:
	default:
	}
	a.vm.typing.mu.Unlock()
}

func (a *App) releaseVMTyping(vmName string) { a.releaseVMTypingForDriver("", vmName) }

func (a *App) releaseVMTypingForDriver(driverID, vmName string) {
	a.vm.typing.mu.Lock()
	names := []string{vmKeyForDriver(driverID, vmName)}
	if vmName == "" {
		names = make([]string, 0, len(a.vm.typing.remoteQueues))
		for name := range a.vm.typing.remoteQueues {
			names = append(names, name)
		}
	}
	for _, name := range names {
		ch := a.vm.typing.remoteQueues[name]
		if ch == nil {
			delete(a.vm.typing.lastHintAt, name)
		} else if !a.vm.typing.closing[name] {
			if a.vm.typing.closing == nil {
				a.vm.typing.closing = make(map[string]bool)
			}
			a.vm.typing.closing[name] = true
			close(ch)
		}
	}
	a.vm.typing.mu.Unlock()
}

func (a *App) runRemoteTextQueue(key, vmName string, ch <-chan remoteTextItem) {
	defer func() {
		a.vm.typing.mu.Lock()
		delete(a.vm.typing.remoteQueues, key)
		delete(a.vm.typing.lastHintAt, key)
		delete(a.vm.typing.closing, key)
		a.vm.typing.mu.Unlock()
	}()
	for item := range ch {
		dir := item.vmDir
		combined := item.text
		// Coalesce adjacent queued non-control phrases that arrived while the
		// previous paste was settling.
		if !isControlOnlyText(combined) {
			for draining := true; draining; {
				select {
				case next, ok := <-ch:
					if !ok {
						return // the VM was removed while draining the queue
					}
					if isControlOnlyText(next.text) {
						_, _ = a.injectTextIntoVM(vmName, dir, combined, true)
						combined = next.text
						if next.vmDir != "" {
							dir = next.vmDir
						}
						draining = false
					} else {
						combined += next.text
						if dir == "" && next.vmDir != "" {
							dir = next.vmDir
						}
					}
				default:
					draining = false
				}
			}
		}
		_, _ = a.injectTextIntoVM(vmName, dir, combined, true)
	}
}

// TypeClipboard types or injects the host clipboard's text into a running VM.
func (a *App) TypeClipboard(driverID, name string) (int, error) {
	text, err := a.ui.Current().ClipboardGetText()
	if err != nil {
		return 0, fmt.Errorf("read clipboard: %w", err)
	}
	if text == "" {
		return 0, errors.New("the clipboard has no text")
	}
	return a.TypeText(driverID, name, text)
}
