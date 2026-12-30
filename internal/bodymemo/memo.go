// Package bodymemo keeps one immutable conversion for a single logical request.
package bodymemo

import (
	"crypto/sha256"
	"sync"
)

// Memo must not be copied or shared across client requests.
type Memo struct {
	mu     sync.Mutex
	digest [32]byte
	scope  string
	data   []byte
}

// Prepare borrows src for the call. build must not mutate src, and its
// output stays immutable until all attempts complete.
func (m *Memo) Prepare(src []byte, scope string, build func([]byte) []byte) []byte {
	const maxBytes = 8 << 20
	if len(src) > maxBytes {
		m.Reset()
		return build(src)
	}
	digest := sha256.Sum256(src)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.data != nil && m.scope == scope && m.digest == digest {
		return m.data
	}
	m.data = nil
	data := build(src)
	if cap(data) <= maxBytes {
		m.scope, m.digest, m.data = scope, digest, data
	}
	return data
}
func (m *Memo) Reset() { m.mu.Lock(); m.scope = ""; m.data = nil; m.mu.Unlock() }
