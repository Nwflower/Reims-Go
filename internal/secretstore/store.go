// Package secretstore holds the host's versioned plugin credential formats.
package secretstore

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
)

var (
	ErrUnsupported = errors.New("credential provider or format is unsupported")
	ErrDenied      = errors.New("credential access denied")
	ErrUnavailable = errors.New("credential is inaccessible")
	ErrCorrupt     = errors.New("invalid or unauthenticated credential")
	ErrLegacy      = errors.New("stored secret is not protected")
)

type Scope struct{ Plugin, VM, Setting string }

// Store returns JSON-compatible protected values for atomic persistence alongside settings.
type Store interface {
	Protect(Scope, string) (any, error)
	Open(Scope, any) (string, error)
}

const (
	dpapiPrefix         = "dpapi:v1:"
	keychainPrefix      = "keychain:v1:"
	secretServicePrefix = "secret_service:v1:"
	marker              = "$secret"
)

var versioned = regexp.MustCompile("(?i)^[a-z0-9_.-]+:v[0-9]+:")

// IsEnvelope recognizes reserved formats even after a schema change. Ordinary
// plugin settings may use their own versioned identifiers.
func IsEnvelope(value any) bool {
	switch v := value.(type) {
	case string:
		name, _, ok := strings.Cut(v, ":")
		return ok && (strings.EqualFold(name, "dpapi") || strings.EqualFold(name, "keychain") || strings.EqualFold(name, "secret_service"))
	case map[string]any:
		_, ok := v[marker]
		return ok
	}
	return false
}

type provider struct {
	prefix     string
	seal, open func(Scope, []byte) ([]byte, error)
}

func (p provider) Protect(scope Scope, text string) (any, error) {
	if p.seal == nil {
		return nil, ErrUnsupported
	}
	if text == "" {
		return nil, ErrCorrupt
	}
	plain := []byte(text)
	defer clear(plain)
	data, err := p.seal(scope, plain)
	if err != nil {
		return nil, err
	}
	encoded := p.prefix + base64.StdEncoding.EncodeToString(data)
	if p.prefix == dpapiPrefix {
		return encoded, nil
	}
	// Old clients migrate arbitrary strings as legacy passwords. Give them a
	// non-string value so a downgrade cannot type or re-encrypt the envelope.
	return map[string]any{marker: encoded}, nil
}

func (p provider) Open(scope Scope, value any) (string, error) {
	var encoded string
	switch v := value.(type) {
	case string:
		// Within a secret field, never migrate an unknown provider as plaintext.
		if !IsEnvelope(v) && !versioned.MatchString(v) {
			return "", ErrLegacy
		}
		if !strings.HasPrefix(v, dpapiPrefix) {
			return "", ErrUnsupported
		}
		encoded = v
	case map[string]any:
		if len(v) != 1 {
			return "", ErrCorrupt
		}
		text, ok := v[marker].(string)
		if !ok || (!IsEnvelope(text) && !versioned.MatchString(text)) {
			return "", ErrCorrupt
		}
		if !strings.HasPrefix(text, keychainPrefix) && !strings.HasPrefix(text, secretServicePrefix) {
			return "", ErrUnsupported
		}
		encoded = text
	default:
		return "", ErrCorrupt
	}
	if p.open == nil || !strings.HasPrefix(encoded, p.prefix) {
		return "", ErrUnsupported
	}
	body := strings.TrimPrefix(encoded, p.prefix)
	data, err := base64.StdEncoding.Strict().DecodeString(body)
	if err != nil || len(data) == 0 || base64.StdEncoding.EncodeToString(data) != body {
		return "", ErrCorrupt
	}
	plain, err := p.open(scope, data)
	if err != nil {
		return "", err
	}
	defer clear(plain)
	if len(plain) == 0 {
		return "", ErrCorrupt
	}
	return string(plain), nil
}

// NewVault uses a 256-bit master key. key must return a fresh copy and may
// initialize a missing key only when create is true. Reads never replace a key.
func NewVault(key func(create bool) ([]byte, error)) Store {
	return newVault(keychainPrefix, key)
}

func newVault(prefix string, key func(create bool) ([]byte, error)) Store {
	crypt := func(sealing bool) func(Scope, []byte) ([]byte, error) {
		return func(scope Scope, data []byte) ([]byte, error) {
			raw, err := key(sealing)
			if err != nil {
				return nil, err
			}
			defer clear(raw)
			if len(raw) != 32 {
				return nil, ErrCorrupt
			}
			block, err := aes.NewCipher(raw)
			if err != nil {
				return nil, err
			}
			gcm, err := cipher.NewGCMWithRandomNonce(block)
			if err != nil {
				return nil, err
			}
			aad, err := json.Marshal([4]string{prefix, scope.Plugin, scope.VM, scope.Setting})
			if err != nil {
				return nil, err
			}
			if sealing {
				return gcm.Seal(nil, nil, data, aad), nil
			}
			plain, err := gcm.Open(nil, nil, data, aad)
			if err != nil {
				return nil, ErrCorrupt
			}
			return plain, nil
		}
	}
	return provider{prefix, crypt(true), crypt(false)}
}
