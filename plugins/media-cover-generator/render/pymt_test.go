package render

import (
	"math"
	"testing"
)

func TestPythonMT19937Reference(t *testing.T) {
	// CPython: random.Random(42).random() == 0.6394267984578837. This checks
	// init_by_array, the twist, tempering and Python's two-word 53-bit float.
	generator := newPythonMT(42)
	if got := generator.randFloat53(); math.Abs(got-0.6394267984578837) > 1e-16 {
		t.Fatalf("Random(42).random() = %.17g, want 0.6394267984578837", got)
	}
}

func TestPythonMTRandBytes(t *testing.T) {
	first := newPythonMT(71423).randBytes(37)
	second := newPythonMT(71423).randBytes(37)
	if len(first) != 37 {
		t.Fatalf("randBytes length = %d, want 37", len(first))
	}
	for i := range first {
		if first[i] != second[i] {
			t.Fatalf("randBytes is not deterministic at byte %d", i)
		}
	}
	// The partial final word must consume exactly one extra MT word, matching
	// getrandbits(8*n) in CPython.
	full := newPythonMT(71423).randBytes(36)
	for i := 0; i < 36; i++ {
		if first[i] != full[i] {
			t.Fatalf("partial randBytes diverged from full words at byte %d", i)
		}
	}
}
