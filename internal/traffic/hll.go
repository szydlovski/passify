package traffic

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math"
	"math/bits"
)

// HLL is a HyperLogLog sketch with 2^12 registers (4 KiB, about 1.6 %
// error): it counts distinct visitors without keeping who they were, and
// sketches of different days merge into a range's count.
type HLL struct{ reg [1 << hllP]uint8 }

const hllP = 12

func NewHLL() *HLL { return &HLL{} }

// Add counts value, hashed with salt.
func (h *HLL) Add(salt []byte, value string) {
	sum := sha256.Sum256(append(append([]byte(nil), salt...), value...))
	x := binary.BigEndian.Uint64(sum[:8])
	idx := x >> (64 - hllP)
	rest := x<<hllP | 1<<(hllP-1) // never all zeros
	rank := uint8(bits.LeadingZeros64(rest)) + 1
	if rank > h.reg[idx] {
		h.reg[idx] = rank
	}
}

// Merge takes the union with o.
func (h *HLL) Merge(o *HLL) {
	for i, r := range o.reg {
		if r > h.reg[i] {
			h.reg[i] = r
		}
	}
}

// Count estimates the number of distinct values added.
func (h *HLL) Count() int64 {
	m := float64(len(h.reg))
	sum, zeros := 0.0, 0
	for _, r := range h.reg {
		sum += math.Pow(2, -float64(r))
		if r == 0 {
			zeros++
		}
	}
	alpha := 0.7213 / (1 + 1.079/m)
	est := alpha * m * m / sum
	if est <= 2.5*m && zeros > 0 {
		est = m * math.Log(m/float64(zeros)) // linear counting for small sets
	}
	return int64(est + 0.5)
}

func (h *HLL) Bytes() []byte { return append([]byte(nil), h.reg[:]...) }

func ParseHLL(b []byte) (*HLL, error) {
	h := &HLL{}
	if len(b) != len(h.reg) {
		return nil, errors.New("not a visitor sketch")
	}
	copy(h.reg[:], b)
	return h, nil
}
