package usbredir

import "testing"

func TestParseUSBID(t *testing.T) {
	cases := []struct {
		path    string
		wantOK  bool
		wantVID uint16
		wantPID uint16
	}{
		{`\\?\hid#vid_1050&pid_0406&mi_00#8&1234`, true, 0x1050, 0x0406},
		{`USB\VID_1050&PID_0402\0001`, true, 0x1050, 0x0402},
		{`\\?\hid#vid_096e&pid_0858#0`, true, 0x096E, 0x0858},
		{`\\?\hid#nopid`, false, 0, 0},
		{``, false, 0, 0},
	}
	for _, tc := range cases {
		id, ok := ParseUSBID(tc.path)
		if ok != tc.wantOK {
			t.Fatalf("ParseUSBID(%q) ok=%v, want %v", tc.path, ok, tc.wantOK)
		}
		if ok && (id.VendorID != tc.wantVID || id.ProductID != tc.wantPID) {
			t.Fatalf("ParseUSBID(%q) = %s, want %04x:%04x", tc.path, id, tc.wantVID, tc.wantPID)
		}
	}
}

func TestParseHexUint16(t *testing.T) {
	v, err := ParseHexUint16("0x1050")
	if err != nil || v != 0x1050 {
		t.Fatalf("ParseHexUint16(0x1050) = %x, %v", v, err)
	}
	v, err = ParseHexUint16("0406")
	if err != nil || v != 0x0406 {
		t.Fatalf("ParseHexUint16(0406) = %x, %v", v, err)
	}
	if _, err := ParseHexUint16(""); err == nil {
		t.Fatal("expected error for empty string")
	}
	if _, err := ParseHexUint16("0x1FFFF"); err == nil {
		t.Fatal("expected error for overflow")
	}
}
