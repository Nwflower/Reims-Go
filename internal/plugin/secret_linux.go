//go:build linux

package plugin

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"os"
	"os/user"
	"strings"
)

// Linux has no direct DPAPI equivalent. Derive a stable local key from the
// machine ID and UID so stored secrets are not plaintext on disk, while
// keeping the value usable across app restarts without a prompt.
func secretKey() ([]byte, error) {
	machineID := ""
	if raw, err := os.ReadFile("/etc/machine-id"); err == nil {
		machineID = strings.TrimSpace(string(raw))
	}
	if machineID == "" {
		if raw, err := os.ReadFile("/var/lib/dbus/machine-id"); err == nil {
			machineID = strings.TrimSpace(string(raw))
		}
	}
	uid := "0"
	if u, err := user.Current(); err == nil {
		uid = u.Uid
	}
	if machineID == "" {
		return nil, errors.New("cannot derive secret key: machine id unavailable")
	}
	sum := sha256.Sum256([]byte("reims-go-linux-secret:" + machineID + ":" + uid))
	return sum[:], nil
}

func secretAEAD() (cipher.AEAD, error) {
	key, err := secretKey()
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func protectSecretBytes(plain []byte) ([]byte, error) {
	aead, err := secretAEAD()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, plain, nil), nil
}

func unprotectSecretBytes(ciphertext []byte) ([]byte, error) {
	aead, err := secretAEAD()
	if err != nil {
		return nil, err
	}
	if len(ciphertext) < aead.NonceSize() {
		return nil, errors.New("invalid protected secret")
	}
	nonce := ciphertext[:aead.NonceSize()]
	return aead.Open(nil, nonce, ciphertext[aead.NonceSize():], nil)
}
