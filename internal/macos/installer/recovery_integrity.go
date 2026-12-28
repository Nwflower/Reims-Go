package installer

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"math/big"
	"os"
	"slices"

	"github.com/Nwflower/reims-go/internal/downloader"
)

// Apple EFI ROM public key 1, as documented by OpenCorePkg's macrecovery
// verifier and reims-util 7867384, src/chunklist.rs:24-31.
var appleRecoveryKey = rsa.PublicKey{
	N: func() *big.Int {
		n, _ := new(big.Int).SetString(
			"C3E748CAD9CD384329E10E25A91E43E1A762FF529ADE578C935BDDF9B13F2179"+
				"D4855E6FC89E9E29CA12517D17DFA1EDCE0BEBF0EA7B461FFE61D94E2BDF72C196F89ACD3536B644064014DAE25A15DB"+
				"6BB0852ECBD120916318D1CCDEA3C84C92ED743FC176D0BACA920D3FCF3158AFF731F88CE0623182A8ED67E650515F7"+
				"5745909F07D415F55FC15A35654D118C55A462D37A3ACDA08612F3F3F6571761EFCCBCC299AEE99B3A4FD6212CCFFF5E"+
				"F37A2C334E871191F7E1C31960E010A54E86FA3F62E6D6905E1CD57732410A3EB0C6B4DEFDABE9F59BF1618758C751C"+
				"D56CEF851D1C0EAA1C558E37AC108DA9089863D20E2E7E4BF475EC66FE6B3EFDCF", 16)
		return n
	}(),
	E: 65537,
}

func parseSignedRecoveryChunklist(data []byte) (*downloader.Chunklist, error) {
	return verifySignedRecoveryChunklist(data, &appleRecoveryKey)
}

func verifySignedRecoveryChunklist(data []byte, key *rsa.PublicKey) (*downloader.Chunklist, error) {
	const headerSize, entrySize, rsaMethod = 36, 36, 1
	if len(data) < headerSize+key.Size() || data[10] != rsaMethod {
		return nil, fmt.Errorf("recovery chunklist is missing an Apple RSA signature")
	}
	end := len(data) - key.Size()
	if binary.LittleEndian.Uint32(data[4:8]) != headerSize ||
		binary.LittleEndian.Uint64(data[20:28]) != headerSize ||
		binary.LittleEndian.Uint64(data[28:36]) != uint64(end) ||
		(end-headerSize)%entrySize != 0 ||
		binary.LittleEndian.Uint64(data[12:20]) != uint64((end-headerSize)/entrySize) {
		return nil, fmt.Errorf("invalid signed recovery chunklist layout")
	}
	sig := bytes.Clone(data[end:])
	slices.Reverse(sig) // CNKL stores the RSA signature little-endian.
	sum := sha256.Sum256(data[:end])
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig); err != nil {
		return nil, fmt.Errorf("verify Apple recovery chunklist: %w", err)
	}
	return downloader.ParseCNKL(data)
}

// Verify the actual file before publishing it, including bytes resumed from
// disk and bytes written by an external download provider.
func verifyRecoveryImage(ctx context.Context, path string, cl *downloader.Chunklist) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() != cl.TotalSize {
		return fmt.Errorf("recovery image size %d differs from signed size %d", info.Size(), cl.TotalSize)
	}
	return verifyChunks(ctx, f, cl)
}

func verifyChunks(ctx context.Context, f io.Reader, cl *downloader.Chunklist) error {
	hash := sha256.New()
	for _, chunk := range cl.Chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		hash.Reset()
		if _, err := io.CopyN(hash, f, chunk.Size); err != nil {
			return fmt.Errorf("read image chunk %d: %w", chunk.Index, err)
		}
		if !bytes.Equal(hash.Sum(nil), chunk.SHA256[:]) {
			return fmt.Errorf("image chunk %d differs from its checksum", chunk.Index)
		}
	}
	return nil
}
