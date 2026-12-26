package digest

import (
	"bytes"
	"hash"
	"testing"
)

// written is a hash that keeps what it is given.
type written struct {
	hash.Hash
	bytes []byte
}

func (w *written) Write(p []byte) (int, error) {
	w.bytes = append(w.bytes, p...)
	return len(p), nil
}

// A number goes into a digest with all of its 64 bits, whatever machine this
// is built for. On one of 32 bits this test would not compile if a number
// were taken as an int.
func TestANumberInADigestIsWhole(t *testing.T) {
	for n, want := range map[int64][]byte{
		1:         {0, 0, 0, 0, 0, 0, 0, 1},
		1<<32 + 1: {0, 0, 0, 1, 0, 0, 0, 1},
		-1:        {255, 255, 255, 255, 255, 255, 255, 255},
	} {
		w := &written{}
		Digest{w}.Number(n)
		if !bytes.Equal(w.bytes, want) {
			t.Errorf("%d is written as %v", n, w.bytes)
		}
	}
}

// Where one text ends and the next begins is a part of the digest.
func TestTextsAreKeptApart(t *testing.T) {
	of := func(texts ...string) [Size]byte {
		d := New()
		d.Text(texts...)
		return d.Bytes()
	}
	if of("ab", "c") == of("a", "bc") || of("a") == of("a", "") || of("a", "b") != of("a", "b") {
		t.Error("two lists of texts are written alike")
	}
	yes, no := New(), New()
	yes.Flag(true)
	no.Flag(false)
	if yes.Hex() == no.Hex() || len(yes.Hex()) != 2*Size {
		t.Error("a yes and a no are written alike")
	}
}
