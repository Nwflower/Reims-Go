package reimsos

import (
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
)

const (
	efiX509       = "a5c059a1-94e4-4aa7-87b5-ab155c2bf072"
	efiSHA256     = "c1c41626-504c-4092-aca9-41f936934328"
	efiX509SHA256 = "3bd2a492-96c0-4079-b420-fcf98ef103ed"
	efiX509SHA384 = "7076876e-80c2-4ee6-aad2-28b349a6865b"
	efiX509SHA512 = "446dbf63-2502-4cda-bcfa-2465d2b0fe9d"
)

// Pin the DER certificates, never a display name. Windows UEFI CA 2023
// signs Windows boot loaders and cannot establish third-party shim trust.
func microsoftThirdPartyCA(cert *x509.Certificate) bool {
	sum := sha256.Sum256(cert.Raw)
	switch hex.EncodeToString(sum[:]) {
	case "48e99b991f57fc52f76149599bff0a58c47154229b9f8d603ac40d3500248507", // Microsoft Corporation UEFI CA 2011
		"f6124e34125bee3fe6d79a574eaa7b91c0e7bd9d929c1a321178efd611dad901": // Microsoft UEFI CA 2023
		return cert.IsCA
	}
	return false
}

type signatureDB struct {
	certs  []*x509.Certificate
	hashes map[string]bool
}

// Parse every EFI_SIGNATURE_LIST, including lists after a potential match.
// Unsupported formats or malformed tails leave the entire observation unknown.
func parseSignatureDB(raw []byte) (*signatureDB, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	db := &signatureDB{hashes: make(map[string]bool)}
	for len(raw) > 0 {
		if len(raw) < 28 {
			return nil, false
		}
		kind := efiGUID(raw[:16])
		size := int(binary.LittleEndian.Uint32(raw[16:]))
		header := binary.LittleEndian.Uint32(raw[20:])
		stride := int(binary.LittleEndian.Uint32(raw[24:]))
		if header != 0 || size <= 28 || size > len(raw) || stride <= 16 || (size-28)%stride != 0 {
			return nil, false
		}
		entries := raw[28:size]
		raw = raw[size:]
		for len(entries) > 0 {
			data := entries[16:stride] // skip SignatureOwner
			entries = entries[stride:]
			switch kind {
			case efiX509:
				cert, err := x509.ParseCertificate(data)
				if err != nil {
					return nil, false
				}
				db.certs = append(db.certs, cert)
				sum := sha256.Sum256(cert.RawTBSCertificate)
				db.hashes[string(sum[:])] = true
			case efiSHA256:
				if len(data) != sha256.Size {
					return nil, false
				}
				db.hashes[string(data)] = true
			case efiX509SHA256, efiX509SHA384, efiX509SHA512:
				n := map[string]int{efiX509SHA256: 32, efiX509SHA384: 48, efiX509SHA512: 64}[kind]
				if len(data) != n+16 {
					return nil, false
				}
				// No signed timestamp evidence. Treat any listed TBS hash as revoked.
				db.hashes[string(data[:n])] = true
			default:
				return nil, false
			}
		}
	}
	return db, true
}

func (db *signatureDB) revoked(cert *x509.Certificate) bool {
	der := sha256.Sum256(cert.Raw)
	tbs := cert.RawTBSCertificate
	a, b, c := sha256.Sum256(tbs), sha512.Sum384(tbs), sha512.Sum512(tbs)
	return db.hashes[string(der[:])] || db.hashes[string(a[:])] || db.hashes[string(b[:])] || db.hashes[string(c[:])]
}

func (read firmwareReader) thirdPartyTrust() EvidenceState {
	allowed, errDB := read("db")
	forbidden, errDBX := read("dbx")
	if errDB != nil || errDBX != nil {
		return EvidenceUnknown
	}
	db, ok := parseSignatureDB(allowed)
	if !ok {
		return EvidenceUnknown
	}
	dbx, ok := parseSignatureDB(forbidden)
	if !ok {
		return EvidenceUnknown
	}
	for _, cert := range db.certs {
		if microsoftThirdPartyCA(cert) && !dbx.revoked(cert) {
			return EvidenceTrue
		}
	}
	return EvidenceFalse
}
