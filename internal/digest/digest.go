// Package digest writes texts and numbers into a hash so that where one ends
// and the next begins is a part of what is hashed. No two different lists of
// them are written alike.
package digest

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
)

// Size is the length of a finished digest in bytes.
const Size = sha256.Size

// Digest is a SHA-256 under way.
type Digest struct{ hash.Hash }

// New returns a digest of nothing yet.
func New() Digest { return Digest{sha256.New()} }

// Number adds a number: eight bytes, the highest first.
func (d Digest) Number(n int64) {
	var bytes [8]byte
	binary.BigEndian.PutUint64(bytes[:], uint64(n))
	d.Write(bytes[:])
}

// Flag adds a yes or a no, as the number one or zero.
func (d Digest) Flag(on bool) {
	if on {
		d.Number(1)
	} else {
		d.Number(0)
	}
}

// Text adds texts, each preceded by its length in bytes.
func (d Digest) Text(texts ...string) {
	for _, text := range texts {
		d.Number(int64(len(text)))
		d.Write([]byte(text))
	}
}

// Bytes returns what the digest has become.
func (d Digest) Bytes() [Size]byte { return [Size]byte(d.Sum(nil)) }

// Hex returns the same in hexadecimal digits.
func (d Digest) Hex() string { return hex.EncodeToString(d.Sum(nil)) }
