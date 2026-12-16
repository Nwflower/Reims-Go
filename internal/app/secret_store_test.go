package app

import (
	"crypto/rand"

	"github.com/Nwflower/reims-go/internal/secretstore"
)

// Each fixture has an independent master key and never opens the user's Keychain.
func testSecretStore() secretstore.Store {
	var key [32]byte
	rand.Read(key[:])
	return secretstore.NewVault(func(bool) ([]byte, error) { return append([]byte(nil), key[:]...), nil })
}
