package netuplink

import (
	"strings"
	"sync"
)

// KeyedLock serializes work per VM name, ignoring case. The zero value is
// ready to use, and an entry lives only while someone holds or waits for it.
type KeyedLock struct {
	mu      sync.Mutex
	entries map[string]*keyedEntry
}

type keyedEntry struct {
	mu   sync.Mutex
	refs int
}

func keyOf(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// Lock blocks until the name is free and returns the function that releases it.
func (l *KeyedLock) Lock(name string) (unlock func()) {
	key := keyOf(name)
	l.mu.Lock()
	entry := l.entries[key]
	if entry == nil {
		entry = &keyedEntry{}
		if l.entries == nil {
			l.entries = map[string]*keyedEntry{}
		}
		l.entries[key] = entry
	}
	// A waiter takes its reference first, so a leaving holder never splits one
	// VM into two locks.
	entry.refs++
	l.mu.Unlock()
	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		l.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(l.entries, key)
		}
		l.mu.Unlock()
	}
}
