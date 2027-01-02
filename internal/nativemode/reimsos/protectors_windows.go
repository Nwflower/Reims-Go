//go:build windows

package reimsos

import (
	"fmt"
	"unsafe"

	"github.com/go-ole/go-ole"
	"golang.org/x/sys/windows"
)

var (
	automation   = windows.NewLazySystemDLL("oleaut32.dll")
	arrayDim     = automation.NewProc("SafeArrayGetDim")
	arrayType    = automation.NewProc("SafeArrayGetVartype")
	arrayLower   = automation.NewProc("SafeArrayGetLBound")
	arrayUpper   = automation.NewProc("SafeArrayGetUBound")
	arrayElement = automation.NewProc("SafeArrayGetElement")
)

// Verify the descriptor before choosing the destination buffer for GetElement.
// Even a positive match requires every ID to be readable.
func protectorIDsPresent(ids *ole.VARIANT) (bool, error) {
	if ids.Val == 0 || (ids.VT != ole.VT_ARRAY|ole.VT_BSTR && ids.VT != ole.VT_ARRAY|ole.VT_VARIANT) {
		return false, fmt.Errorf("invalid protector array type %v", ids.VT)
	}
	a := uintptr(ids.Val)
	if dim, _, _ := arrayDim.Call(a); uint32(dim) != 1 {
		return false, fmt.Errorf("invalid protector array dimension %d", dim)
	}
	var kind uint16
	if hr, _, _ := arrayType.Call(a, uintptr(unsafe.Pointer(&kind))); uint32(hr) != 0 || ole.VT(kind) != ids.VT&^ole.VT_ARRAY {
		return false, fmt.Errorf("invalid protector element type")
	}
	var lo, hi int32
	if hr, _, _ := arrayLower.Call(a, 1, uintptr(unsafe.Pointer(&lo))); uint32(hr) != 0 {
		return false, fmt.Errorf("protector lower bound: HRESULT %#x", uint32(hr))
	}
	if hr, _, _ := arrayUpper.Call(a, 1, uintptr(unsafe.Pointer(&hi))); uint32(hr) != 0 {
		return false, fmt.Errorf("protector upper bound: HRESULT %#x", uint32(hr))
	}
	count, err := protectorArrayCount(lo, hi)
	if err != nil {
		return false, err
	}
	if count == 0 {
		return false, nil
	}
	for i := int64(0); i < count; i++ {
		if err := readProtectorID(a, ole.VT(kind), int32(int64(lo)+i)); err != nil {
			return false, err
		}
	}
	return true, nil
}

func protectorArrayCount(lo, hi int32) (int64, error) {
	count := int64(hi) - int64(lo) + 1
	if count < 0 {
		return 0, fmt.Errorf("invalid protector array bounds [%d, %d]", lo, hi)
	}
	if count > 256 {
		return 0, fmt.Errorf("too many protector IDs: %d", count)
	}
	return count, nil
}

func readProtectorID(a uintptr, kind ole.VT, index int32) error {
	var element ole.VARIANT
	dst := unsafe.Pointer(&element)
	if kind == ole.VT_BSTR {
		// GetElement copies the BSTR. Let VariantClear free that copy.
		element.VT = ole.VT_BSTR
		dst = unsafe.Pointer(&element.Val)
	}
	defer element.Clear()
	if hr, _, _ := arrayElement.Call(a, uintptr(unsafe.Pointer(&index)), uintptr(dst)); uint32(hr) != 0 {
		return fmt.Errorf("protector ID %d: HRESULT %#x", index, uint32(hr))
	}
	if element.VT != ole.VT_BSTR || element.Val == 0 || element.ToString() == "" {
		return fmt.Errorf("invalid protector ID %d", index)
	}
	return nil
}
