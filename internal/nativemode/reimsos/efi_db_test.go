package reimsos

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"os"
	"testing"
)

// Public DER fixtures converted to PEM from:
// https://www.microsoft.com/pkiops/certs/MicCorUEFCA2011_2011-06-27.crt
// https://github.com/microsoft/secureboot_objects/tree/main/PreSignedObjects/DB/Certificates
func testCert(t *testing.T, name string) *x509.Certificate {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name + ".pem")
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(data)
	if block == nil {
		t.Fatal("missing certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

const (
	x509Wire   = "a159c0a5e494a74a87b5ab155c2bf072"
	sha256Wire = "2616c4c14c509240aca941f936934328"
	tbs256Wire = "92a4d23bc0967940b420fcf98ef103ed"
	tbs384Wire = "6e877670c280e64eaad228b349a6865b"
	tbs512Wire = "63bf6d440225da4cbcfa2465d2b0fe9d"
)

func signatureList(kind string, data ...[]byte) []byte {
	list, err := hex.DecodeString(kind)
	if err != nil {
		panic(err)
	}
	size := uint32(len(data[0]) + 16)
	list = binary.LittleEndian.AppendUint32(list, 28+size*uint32(len(data)))
	list = binary.LittleEndian.AppendUint32(list, 0)
	list = binary.LittleEndian.AppendUint32(list, size)
	for _, payload := range data {
		list = append(list, make([]byte, 16)...)
		list = append(list, payload...)
	}
	return list
}

func TestThirdPartyTrust(t *testing.T) {
	cert := testCert(t, "microsoft-uefi-2023")
	db := signatureList(x509Wire, cert.Raw)
	old := signatureList(x509Wire, testCert(t, "microsoft-uefi-2011").Raw)
	windows := signatureList(x509Wire, testCert(t, "windows-uefi-2023").Raw)
	clear := signatureList(sha256Wire, make([]byte, 32))
	fake := bytes.Clone(db)
	fake[len(fake)-1] ^= 1 // same subject, different signed certificate
	a, b, c := sha256.Sum256(cert.RawTBSCertificate), sha512.Sum384(cert.RawTBSCertificate), sha512.Sum512(cert.RawTBSCertificate)
	for _, tc := range []struct {
		name               string
		allowed, forbidden []byte
		want               EvidenceState
	}{
		{"2011", old, clear, EvidenceTrue},
		{"2023", db, clear, EvidenceTrue},
		{"Windows only", windows, clear, EvidenceFalse},
		{"spoofed subject", fake, clear, EvidenceFalse},
		{"other trusted CA", bytes.Join([][]byte{old, db}, nil), old, EvidenceTrue},
		{"revoked DER", db, bytes.Join([][]byte{clear, db}, nil), EvidenceFalse},
		{"revoked TBS256", db, signatureList(tbs256Wire, make([]byte, 48), append(a[:], make([]byte, 16)...)), EvidenceFalse},
		{"revoked TBS384", db, signatureList(tbs384Wire, append(b[:], make([]byte, 16)...)), EvidenceFalse},
		{"revoked TBS512", db, signatureList(tbs512Wire, append(c[:], make([]byte, 16)...)), EvidenceFalse},
		{"empty dbx", db, nil, EvidenceUnknown},
		{"bad DER", signatureList(x509Wire, []byte("Microsoft UEFI CA 2023")), clear, EvidenceUnknown},
		{"bad tail", append(bytes.Clone(db), 1), clear, EvidenceUnknown},
		{"short dbx", db, clear[:len(clear)-1], EvidenceUnknown},
		{"unknown list", db, signatureList("00000000000000000000000000000000", []byte{1}), EvidenceUnknown},
		{"invalid hash length", db, signatureList(tbs256Wire, a[:]), EvidenceUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testFirmware{vars: map[string][]byte{"db": tc.allowed, "dbx": tc.forbidden}}
			if got := firmwareReader(s.ReadVar).thirdPartyTrust(); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
	for _, offset := range []int{16, 20, 24} {
		for _, bad := range []uint32{0, 1, 16, 28, ^uint32(0)} {
			if offset == 20 && bad == 0 {
				continue
			}
			raw := bytes.Clone(clear)
			binary.LittleEndian.PutUint32(raw[offset:], bad)
			if _, ok := parseSignatureDB(raw); ok {
				t.Fatalf("accepted field %d = %d", offset, bad)
			}
		}
	}
}
