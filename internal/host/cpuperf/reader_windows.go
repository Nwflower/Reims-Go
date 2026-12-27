//go:build windows

package cpuperf

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	pdhFmtDouble   = 0x00000200
	pdhFmtNoCap100 = 0x00008000
	// The value is relative to base speed: above 100 is turbo.
	performanceCounter = `\Processor Information(_Total)\% Processor Performance`
)

var (
	pdh                  = windows.NewLazySystemDLL("pdh.dll")
	pdhOpenQuery         = pdh.NewProc("PdhOpenQueryW")
	pdhAddEnglishCounter = pdh.NewProc("PdhAddEnglishCounterW")
	pdhCollectQueryData  = pdh.NewProc("PdhCollectQueryData")
	pdhGetFormattedValue = pdh.NewProc("PdhGetFormattedCounterValue")
	pdhCloseQuery        = pdh.NewProc("PdhCloseQuery")
)

// pdhCounterValue is PDH_FMT_COUNTERVALUE holding a double.
type pdhCounterValue struct {
	status uint32
	_      uint32
	value  float64
}

// newReader opens a query that lives as long as the process: each value is the
// average since the previous read, so the first read has none.
func newReader() func() (float64, bool) {
	unavailable := func() (float64, bool) { return 0, false }
	path, err := windows.UTF16PtrFromString(performanceCounter)
	if err != nil || pdhAddEnglishCounter.Find() != nil {
		return unavailable
	}
	var query, counter uintptr
	if r, _, _ := pdhOpenQuery.Call(0, 0, uintptr(unsafe.Pointer(&query))); r != 0 {
		return unavailable
	}
	if r, _, _ := pdhAddEnglishCounter.Call(query, uintptr(unsafe.Pointer(path)), 0, uintptr(unsafe.Pointer(&counter))); r != 0 {
		_, _, _ = pdhCloseQuery.Call(query)
		return unavailable
	}
	return func() (float64, bool) {
		if r, _, _ := pdhCollectQueryData.Call(query); r != 0 {
			return 0, false
		}
		var out pdhCounterValue
		r, _, _ := pdhGetFormattedValue.Call(counter, pdhFmtDouble|pdhFmtNoCap100, 0, uintptr(unsafe.Pointer(&out)))
		return out.value, r == 0 && out.status <= 1 && out.value > 0
	}
}
