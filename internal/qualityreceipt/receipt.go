// Package qualityreceipt correlates an opt-in test with the independent
// receiving node without logging a source address, URL or authorization value.
package qualityreceipt

import (
	"crypto/sha256"
	"encoding/hex"
)

// ID binds a fresh random per-call request ID to its normalized TCP peer.
func ID(requestID, ip string) string {
	d := sha256.Sum256([]byte(requestID + "\x00" + ip))
	return hex.EncodeToString(d[:12])
}
