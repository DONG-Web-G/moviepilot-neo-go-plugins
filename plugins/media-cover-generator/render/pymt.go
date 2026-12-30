package render

// This file implements CPython's Mersenne Twister seeding and randbytes
// sequence. The upstream background grain calls
// random.Random(71423).randbytes(w*h*3); using the same generator keeps the
// texture deterministic and close to the reference, even though Pillow's
// subsequent integer LUT arithmetic is reproduced separately.

const (
	mtN         = 624
	mtM         = 397
	mtMatrixA   = 0x9908b0df
	mtUpperMask = 0x80000000
	mtLowerMask = 0x7fffffff
)

type pythonMT struct {
	state [mtN]uint32
	index int
}

func newPythonMT(seed uint32) *pythonMT {
	r := &pythonMT{}
	r.initByArray([]uint32{seed})
	return r
}

func (r *pythonMT) initGenrand(seed uint32) {
	r.state[0] = seed
	for i := 1; i < mtN; i++ {
		r.state[i] = 1812433253*(r.state[i-1]^(r.state[i-1]>>30)) + uint32(i)
	}
	r.index = mtN
}

func (r *pythonMT) initByArray(key []uint32) {
	r.initGenrand(19650218)
	i, j := 1, 0
	k := mtN
	if len(key) > k {
		k = len(key)
	}
	for ; k > 0; k-- {
		r.state[i] = (r.state[i] ^ ((r.state[i-1] ^ (r.state[i-1] >> 30)) * 1664525)) + key[j] + uint32(j)
		i++
		j++
		if i >= mtN {
			r.state[0] = r.state[mtN-1]
			i = 1
		}
		if j >= len(key) {
			j = 0
		}
	}
	for k = mtN - 1; k > 0; k-- {
		r.state[i] = (r.state[i] ^ ((r.state[i-1] ^ (r.state[i-1] >> 30)) * 1566083941)) - uint32(i)
		i++
		if i >= mtN {
			r.state[0] = r.state[mtN-1]
			i = 1
		}
	}
	r.state[0] = 0x80000000
	r.index = mtN
}

func (r *pythonMT) uint32() uint32 {
	if r.index >= mtN {
		for i := 0; i < mtN; i++ {
			y := (r.state[i] & mtUpperMask) | (r.state[(i+1)%mtN] & mtLowerMask)
			r.state[i] = r.state[(i+mtM)%mtN] ^ (y >> 1)
			if y&1 != 0 {
				r.state[i] ^= mtMatrixA
			}
		}
		r.index = 0
	}
	y := r.state[r.index]
	r.index++
	y ^= y >> 11
	y ^= (y << 7) & 0x9d2c5680
	y ^= (y << 15) & 0xefc60000
	y ^= y >> 18
	return y
}

// randFloat53 mirrors Python's random.random() (two tempered words, 53 bits).
// It exists so tests can validate the generator against the known CPython
// output for seed 42.
func (r *pythonMT) randFloat53() float64 {
	a := r.uint32() >> 5
	b := r.uint32() >> 6
	return (float64(a)*67108864.0 + float64(b)) * (1.0 / 9007199254740992.0)
}

// randBytes mirrors Python 3.9+ random.Random.randbytes(n). getrandbits(8*n)
// consumes ceil(n/4) 32-bit words; the final partial word contributes its most
// significant bytes, because getrandbits right-shifts the last word.
func (r *pythonMT) randBytes(n int) []byte {
	if n <= 0 {
		return []byte{}
	}
	out := make([]byte, n)
	full := n / 4
	for i := 0; i < full; i++ {
		value := r.uint32()
		base := i * 4
		out[base] = byte(value)
		out[base+1] = byte(value >> 8)
		out[base+2] = byte(value >> 16)
		out[base+3] = byte(value >> 24)
	}
	if rem := n % 4; rem > 0 {
		value := r.uint32() >> (32 - rem*8)
		base := full * 4
		for i := 0; i < rem; i++ {
			out[base+i] = byte(value >> (8 * i))
		}
	}
	return out
}
