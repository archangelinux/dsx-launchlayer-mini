package store

import (
	"crypto/rand"
	"encoding/hex"
)

// 32 hex characters from 16 random bytes
func NewID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}
