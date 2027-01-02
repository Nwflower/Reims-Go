// Package protocol contains the private messages shared by Core and its view.
package protocol

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/json"

	"github.com/Nwflower/reims-go/internal/coreipc"
)

const (
	Connect        = "ui/connect"
	Loading        = "ui/loading"
	Ready          = "ui/ready"
	CloseRequested = "core/windowCloseRequested"
	FrontendEvent  = "core/event"
	DeliverEvent   = "ui/event"
	StateChanged   = "reims:state-changed"
	Detach         = "detach"
	QuitCore       = "quit_core"
	KeepOpen       = "keep_open"
)

type Event struct {
	Name string
	Args []any
	Page uint64 `json:",omitempty"`
}

// The local transport authenticates the peer. Give the asset capability
// additional confidentiality and bind its reply to this UI's fresh challenge.
func endpointCipher(secret coreipc.Token) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, secret[:], nil, "reims-go/desktop/asset-endpoint/v1", 32)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func Seal(secret, challenge coreipc.Token, endpoint coreipc.AssetEndpoint) ([]byte, error) {
	aead, err := endpointCipher(secret)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(endpoint)
	if err != nil {
		return nil, err
	}
	return aead.Seal(nil, nil, data, challenge[:]), nil
}

func Open(secret, challenge coreipc.Token, sealed []byte) (coreipc.AssetEndpoint, error) {
	var endpoint coreipc.AssetEndpoint
	aead, err := endpointCipher(secret)
	if err != nil {
		return endpoint, err
	}
	data, err := aead.Open(nil, nil, sealed, challenge[:])
	if err != nil || json.Unmarshal(data, &endpoint) != nil {
		return endpoint, coreipc.ErrAuth
	}
	return endpoint, nil
}
