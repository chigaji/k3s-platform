// Package secret provides a deliberately small in-memory container for
// credentials which must move directly between an API and Vault.
package secret

import (
	"fmt"
	"sync"
)

const redacted = "[REDACTED]"

// Value owns a mutable copy of sensitive bytes. Call Destroy as soon as the
// receiving system has durably accepted the value. Value must never be logged,
// formatted, marshaled, or placed in onboarding state.
//
// Memory erasure in Go is best-effort: runtime and transport copies may still
// exist. The type primarily prevents accidental string conversion and logging.
type Value struct {
	mu        sync.RWMutex
	bytes     []byte
	destroyed bool
}

// New copies b into a new sensitive Value.
func New(b []byte) *Value {
	return &Value{bytes: append([]byte(nil), b...)}
}

// Copy returns a caller-owned copy. The caller must erase it after use.
func (v *Value) Copy() []byte {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.destroyed {
		return nil
	}
	return append([]byte(nil), v.bytes...)
}

// Destroy overwrites the owned buffer and makes future Copy calls return nil.
func (v *Value) Destroy() {
	v.mu.Lock()
	defer v.mu.Unlock()
	for i := range v.bytes {
		v.bytes[i] = 0
	}
	v.bytes = nil
	v.destroyed = true
}

// Destroyed reports whether Destroy has been called.
func (v *Value) Destroyed() bool {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.destroyed
}

// String always returns a redaction marker.
func (v *Value) String() string { return redacted }

// GoString always returns a redaction marker.
func (v *Value) GoString() string { return redacted }

// Format prevents formatting verbs such as %x or %+v from reflecting the
// private byte slice.
func (v *Value) Format(state fmt.State, _ rune) {
	_, _ = state.Write([]byte(redacted))
}
