//go:build windows

package reimsos

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/go-ole/go-ole"
	"golang.org/x/sys/windows"
)

func TestFirmwareBufferGrowth(t *testing.T) {
	for _, size := range []int{1, 4096, 4097, 16385, 65537, 131073, 262144, 262145} {
		want := bytes.Repeat([]byte{0xab}, size)
		var attempts []int
		got, err := readFirmwareBytes(func(buf []byte) (uintptr, error) {
			attempts = append(attempts, len(buf))
			if len(buf) < size {
				return 0, windows.ERROR_INSUFFICIENT_BUFFER
			}
			return uintptr(copy(buf, want)), windows.ERROR_ACCESS_DENIED // stale last error
		})
		var expected []int
		for _, limit := range []int{4096, 16384, 65536, 131072, 262144} {
			expected = append(expected, limit)
			if size <= limit {
				break
			}
		}
		if !slices.Equal(attempts, expected) {
			t.Fatalf("size=%d buffer sequence %v", size, attempts)
		}
		if size > 262144 {
			if got != nil || !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
				t.Fatal("accepted oversized variable")
			}
		} else if err != nil || !bytes.Equal(got, want) || cap(got) != size {
			t.Fatalf("size=%d len=%d cap=%d err=%v", size, len(got), cap(got), err)
		}
	}
}

func TestFirmwareReadFailure(t *testing.T) {
	for _, tc := range []struct {
		n         uintptr
		err, want error
	}{
		{0, windows.ERROR_ENVVAR_NOT_FOUND, ErrVarNotFound},
		{0, windows.ERROR_ACCESS_DENIED, windows.ERROR_ACCESS_DENIED},
		{0, windows.ERROR_SUCCESS, ErrEvidenceUnknown},
		{4097, nil, ErrEvidenceUnknown},
	} {
		calls := 0
		got, err := readFirmwareBytes(func([]byte) (uintptr, error) { calls++; return tc.n, tc.err })
		if calls != 1 || got != nil || !errors.Is(err, tc.want) {
			t.Fatalf("read %+v: %d calls, len=%d, err=%v", tc, calls, len(got), err)
		}
	}
}

func TestDecodeESP(t *testing.T) {
	var part [144]byte
	var geometry [32]byte
	le := binary.LittleEndian
	le.PutUint32(part[:], 1)
	le.PutUint32(part[24:], testESP().Number)
	copy(part[32:], []byte{0x28, 0x73, 0x2a, 0xc1, 0x1f, 0xf8, 0xd2, 0x11, 0xba, 0x4b, 0x00, 0xa0, 0xc9, 0x3e, 0xc9, 0x3b})
	copy(part[48:], testHD()[24:40])
	for _, sector := range []uint64{512, 4096} {
		le.PutUint64(part[8:], testESP().Start*sector)
		le.PutUint64(part[16:], testESP().Blocks*sector)
		le.PutUint32(geometry[20:], uint32(sector))
		if got, err := decodeESP(part[:], geometry[:]); err != nil || got != testESP() {
			t.Fatalf("sector %d: %+v %v", sector, got, err)
		}
	}
	reject := func(p, g []byte) {
		t.Helper()
		if got, err := decodeESP(p, g); err == nil || got != (GPTPartition{}) {
			t.Fatalf("accepted %+v", got)
		}
	}
	reject(part[:143], geometry[:])
	reject(part[:], geometry[:31])
	for _, i := range []int{0, 8, 15, 16, 23, 24, 32} {
		bad := part
		bad[i] ^= 1
		if i == 15 || i == 23 {
			bad[i] = 0x80
		}
		reject(bad[:], geometry[:])
	}
	var device [12]byte
	le.PutUint32(device[8:], testESP().Number)
	var geo [256]byte
	copy(geo[:], geometry[:])
	for _, media := range []uint32{fixedMedia, removableMedia, 0} {
		le.PutUint32(geo[8:], media)
		v, err := decodeVolume(device, part, geo)
		if v.fixed != (media == fixedMedia) || (err != nil) != (media == 0) {
			t.Fatalf("media %d: %+v %v", media, v, err)
		}
	}
	le.PutUint32(geo[8:], fixedMedia)
	device[8] ^= 1
	if _, err := decodeVolume(device, part, geo); err == nil {
		t.Fatal("device partition number mismatch")
	}
	clear(part[48:64])
	reject(part[:], geometry[:])
	copy(part[48:], testHD()[24:40])
	for _, sector := range []uint32{0, 1, 513, 3000} {
		le.PutUint32(geometry[20:], sector)
		reject(part[:], geometry[:])
	}
}

func TestWMIStatusRequiresInteger(t *testing.T) {
	for _, v := range []ole.VARIANT{ole.NewVariant(ole.VT_NULL, 0), ole.NewVariant(ole.VT_EMPTY, 0), ole.NewVariant(ole.VT_BOOL, 0), ole.NewVariant(ole.VT_I4, -1)} {
		if _, err := wmiUint32(&v, nil); err == nil {
			t.Fatal("accepted invalid status")
		}
	}
	for _, kind := range []ole.VT{ole.VT_I4, ole.VT_UI4} {
		v := ole.NewVariant(kind, 1)
		if got, err := wmiUint32(&v, nil); err != nil || got != 1 {
			t.Fatalf("%s: %d %v", kind, got, err)
		}
	}
	if _, err := wmiUint32(nil, windows.ERROR_ACCESS_DENIED); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatal(err)
	}
}

func TestIncompleteEncryptionNeverPublishesNegatives(t *testing.T) {
	var off uint32
	data := encryptionStatus{ID: "data", Protection: &off, Conversion: &off}
	os := encryptionStatus{ID: "os", Protection: &off, Conversion: &off}
	for _, rows := range [][]encryptionStatus{{data}, {os}, {os, data, data}, {os, data, {ID: "other"}}} {
		p := HostProbe{Policies: map[string]VolumePolicyInput{"data": {}}}
		err := p.readEncryption("os", rows)
		policy := p.Policies["data"]
		if !errors.Is(err, ErrEvidenceUnknown) || p.UEFI.AnyBitLockerActive != EvidenceUnknown || policy.SystemDriveEncrypted != EvidenceUnknown || policy.DataVolumeBitLocker != EvidenceUnknown {
			t.Fatalf("published incomplete results: %+v %v", p, err)
		}
	}
}

func TestBitLockerProviderFailures(t *testing.T) {
	for _, failure := range []string{"", "GetProtectionStatus", "GetConversionStatus", "GetKeyProtectors", "missing IDs"} {
		t.Run(failure, func(t *testing.T) {
			var row encryptionStatus
			err := row.queryStatus(func(method string, args ...any) (*ole.VARIANT, error) {
				result := ole.NewVariant(ole.VT_I4, 0)
				if failure == method {
					result.Val = 5 // IDispatch succeeded but the method failed
					return &result, nil
				}
				switch method {
				case "GetProtectionStatus":
					*args[0].(*ole.VARIANT) = ole.NewVariant(ole.VT_I4, 0)
				case "GetConversionStatus":
					if len(args) != 6 || args[5] != 0 {
						t.Fatal("missing conversion arguments")
					}
					if failure != "" {
						*args[0].(*ole.VARIANT) = ole.NewVariant(ole.VT_UI4, 1)
					} else {
						*args[0].(*ole.VARIANT) = ole.NewVariant(ole.VT_UI4, 0)
					}
				case "GetKeyProtectors":
					if failure != "missing IDs" || args[0] != 3 {
						t.Fatal("unexpected protector query")
					}
				default:
					t.Fatalf("unexpected method %q", method)
				}
				return &result, nil
			})
			if (err == nil) != (failure == "") {
				t.Fatalf("provider %q: %v", failure, err)
			}
		})
	}
}

// Exercise the successful Boot#### path even on a filtered token.
func BenchmarkReadFirmwareAndParse(b *testing.B) {
	option := testLoadOption("Windows Boot Manager", windowsLoader)
	read := func(buf []byte) (uintptr, error) { return uintptr(copy(buf, option)), nil }
	b.ReportAllocs()
	for b.Loop() {
		raw, err := readFirmwareBytes(read)
		if err != nil {
			b.Fatal(err)
		}
		parsed, err := ParseEFILoadOption(raw)
		if err != nil || parsed.windowsDefault(testESP()) != EvidenceTrue {
			b.Fatalf("%+v %v", parsed, err)
		}
	}
}

func BenchmarkProbeHost(b *testing.B) {
	system, err := SystemDriveVolumeGUID()
	if err != nil {
		b.Fatal(err)
	}
	chain := []DiskChainEntry{{VolumeGUID: system}}
	b.ReportAllocs()
	for b.Loop() {
		_, _ = ProbeHost(system, chain, UEFIPreflightInput{})
	}
}

func BenchmarkSystemESP(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := systemESP(); err != nil {
			b.Skip(err)
		}
	}
}

func TestMatchESP(t *testing.T) {
	a := espVolume{0, testESP(), 512, true}
	b := a
	b.disk++
	b.part.GUID = "abcdef01-2345-6789-abcd-0123456789ab"
	external := b
	external.fixed = false
	for _, list := range [][]espVolume{{a}, {external, a}} {
		if got, err := matchESP(a, list); err != nil || got != a.part {
			t.Fatalf("%+v: %v", got, err)
		}
	}
	clone, conflict, offset, length, sector := a, a, a, a, a
	clone.disk++
	conflict.part.GUID = b.part.GUID
	offset.part.Start++
	length.part.Blocks++
	sector.sector *= 8
	for _, list := range [][]espVolume{nil, {external}, {b}, {b, a}, {a, clone}, {a, conflict}, {a, a}, {offset, b}, {length}, {sector}, {clone}, {conflict}} {
		if got, err := matchESP(a, list); err == nil || got != (GPTPartition{}) {
			t.Fatalf("accepted %+v", list)
		}
	}
}

func TestWMIWorkerBound(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	unlock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unlock()
	var calls atomic.Int32
	blocked := func(context.Context) ([]encryptionStatus, error) {
		calls.Add(1)
		<-release
		return nil, nil
	}
	for i := range 5 {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		rows, err := runWMI(ctx, blocked)
		cancel()
		want := errWMIBusy
		if i == 0 {
			want = context.DeadlineExceeded
		}
		if rows != nil || !errors.Is(err, want) {
			t.Fatalf("attempt %d: %v %v", i, rows, err)
		}
	}
	unlock()
	select {
	case wmiSlot <- struct{}{}:
		<-wmiSlot
	case <-time.After(time.Second):
		t.Fatal("worker failed to release slot")
	}
	if calls.Load() != 1 {
		t.Fatalf("started %d workers", calls.Load())
	}
	rows, err := runWMI(t.Context(), func(context.Context) ([]encryptionStatus, error) { return []encryptionStatus{{ID: "ok"}}, nil })
	if err != nil || len(rows) != 1 || rows[0].ID != "ok" {
		t.Fatalf("retry: %v %v", rows, err)
	}
}

// Build real Automation arrays with a nonzero lower bound. The caller owns
// the array via VariantClear, including on provider validation failures.
func testProtectorArray(t *testing.T, kind ole.VT, dims, count int32, fill bool) ole.VARIANT {
	t.Helper()
	bounds := [4]int32{count, -2, 1, 0}
	a, _, _ := automation.NewProc("SafeArrayCreate").Call(uintptr(kind), uintptr(dims), uintptr(unsafe.Pointer(&bounds[0])))
	if a == 0 {
		t.Fatal("SafeArrayCreate")
	}
	v := ole.NewVariant(ole.VT_ARRAY|kind, int64(a))
	if fill {
		id := ole.SysAllocString("protector")
		defer ole.SysFreeString(id)
		element := ole.NewVariant(ole.VT_BSTR, int64(uintptr(unsafe.Pointer(id))))
		index := int32(-2)
		value := unsafe.Pointer(id)
		if kind == ole.VT_VARIANT {
			value = unsafe.Pointer(&element)
		}
		if hr, _, _ := automation.NewProc("SafeArrayPutElement").Call(a, uintptr(unsafe.Pointer(&index)), uintptr(value)); uint32(hr) != 0 {
			v.Clear()
			t.Fatalf("SafeArrayPutElement: %#x", hr)
		}
	}
	return v
}

func TestProtectorElementReadFailure(t *testing.T) {
	if got, err := protectorArrayCount(0, -1); err != nil || got != 0 {
		t.Fatalf("empty bounds = (%d, %v), want (0, nil)", got, err)
	}
	for _, tc := range [][2]int32{{5, 2}, {0, -2}, {-2, 254}} {
		if _, err := protectorArrayCount(tc[0], tc[1]); err == nil {
			t.Fatalf("accepted invalid bounds [%d, %d]", tc[0], tc[1])
		}
	}
	v := testProtectorArray(t, ole.VT_BSTR, 1, 1, true)
	defer v.Clear()
	if err := readProtectorID(uintptr(v.Val), ole.VT_BSTR, -1); err == nil {
		t.Fatal("accepted out-of-bounds element")
	}
	mismatch := ole.NewVariant(ole.VT_ARRAY|ole.VT_VARIANT, v.Val)
	if _, err := protectorIDsPresent(&mismatch); err == nil {
		t.Fatal("accepted mismatched descriptor")
	}
}

func TestProtectorArrays(t *testing.T) {
	for _, tc := range []struct {
		name  string
		kinds []int
		want  EvidenceState
	}{
		{"passphrase", []int{8}, EvidenceTrue},
		{"numeric", []int{3}, EvidenceTrue},
		{"external", []int{2}, EvidenceFalse},
		{"empty", nil, EvidenceFalse},
		{"TPM-numeric", []int{1, 3}, EvidenceTrue},
		{"TPM-external", []int{1, 2}, EvidenceFalse},
		{"2D", nil, EvidenceUnknown},
		{"integer", nil, EvidenceUnknown},
		{"missing second ID", []int{3}, EvidenceUnknown},
		{"oversized", nil, EvidenceUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := encryptionStatus{ID: "data"}
			err := row.queryStatus(func(method string, args ...any) (*ole.VARIANT, error) {
				result := ole.NewVariant(ole.VT_I4, 0)
				switch method {
				case "GetProtectionStatus", "GetConversionStatus":
					*args[0].(*ole.VARIANT) = ole.NewVariant(ole.VT_I4, 1)
				case "GetKeyProtectors":
					kind := args[0].(int)
					if kind != 3 && kind != 8 {
						t.Fatalf("unexpected filter %d", kind)
					}
					vt := ole.VT(ole.VT_BSTR)
					if kind == 8 {
						vt = ole.VT_VARIANT
					}
					dims, count := int32(1), int32(0)
					present := slices.Contains(tc.kinds, kind)
					if present {
						count = 1
					}
					if kind == 8 {
						switch tc.name {
						case "2D":
							dims, count = 2, 1
						case "integer":
							vt = ole.VT_I4
						case "missing second ID":
							count, present = 2, true
						case "oversized":
							count = 257
						}
					}
					*args[1].(*ole.VARIANT) = testProtectorArray(t, vt, dims, count, present)
				default:
					t.Fatal(method)
				}
				return &result, nil
			})
			p := HostProbe{Policies: map[string]VolumePolicyInput{"data": {Filesystem: FSNTFS}}}
			if err == nil {
				var off uint32
				err = p.readEncryption("os", []encryptionStatus{{ID: "os", Protection: &off, Conversion: &off}, row})
			}
			policy := p.Policies["data"]
			if tc.want == EvidenceUnknown {
				if err == nil || policy.DataVolumeBitLocker != EvidenceUnknown || len(policy.BitLockerProtectors) != 0 {
					t.Fatalf("published invalid evidence: %+v %v", policy, err)
				}
				return
			}
			if err != nil || policy.DataVolumeBitLocker != EvidenceTrue {
				t.Fatalf("policy: %+v %v", policy, err)
			}
			err = ValidateDataVolumePolicy(policy)
			if (tc.want == EvidenceTrue && err != nil) || (tc.want == EvidenceFalse && !errors.Is(err, ErrUnsupportedBitLockerProtector)) {
				t.Fatalf("policy: %+v %v", policy, err)
			}
		})
	}
}
