package window

import "fmt"

func MoveToMonitor(pids []uint32, target MonitorInfo, borderless bool) (bool, error) {
	hwnd, pid, unlock, err := lockDisplayWindow(pids)
	if err != nil {
		return false, err
	}
	defer unlock()
	if LivePID(hwnd) != pid {
		return false, fmt.Errorf("%w for pids %v", ErrDisplayWindowNotFound, pids)
	}

	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		procShowWindow.Call(hwnd, swRestore)
		if remaining, _, _ := procIsIconic.Call(hwnd); remaining != 0 {
			return false, fmt.Errorf("could not restore display window for pid %d", pid)
		}
	}
	style, err := getWindowLong(hwnd, gwlStyle)
	if err != nil {
		return false, err
	}
	exStyle, err := getWindowLong(hwnd, gwlExStyle)
	if err != nil {
		return false, err
	}
	rect, monitor, err := getFullscreenGeometry(hwnd, exStyle, false, savedWindowState{})
	if err != nil {
		return false, err
	}
	wasFullscreen := isBorderlessFullscreenRect(style, rect, WindowRect(monitor.Monitor))
	if !borderless && !wasFullscreen {
		work := WindowRect(target.Work)
		bounds := computeWindowedTargetRect(rect, work)
		if err := SetWindowRect(hwnd, bounds, swpNoZOrder|swpNoOwnerZOrder|swpFrameChanged); err != nil {
			return false, err
		}
		return true, nil
	}

	placement, err := getWindowPlacement(hwnd)
	if err != nil {
		return false, err
	}
	current := savedWindowState{pid: pid, style: style, exStyle: exStyle, placement: placement, wasFullscreen: wasFullscreen}
	bounds := WindowRect(target.Monitor)
	if err := resizeWindowFrame(hwnd, style&^windowFrameStyles, exStyle&^windowFrameExStyles, bounds); err != nil {
		return false, rollbackWindowState(hwnd, current, err)
	}
	fullscreenState.remember(hwnd, current, bounds)
	markTaskbarFullscreen(hwnd, true)
	return true, nil
}
