package pack

import (
	"context"
	"errors"
	"math"
	"testing"
)

// TestSimpleDecode64MatchesWidenedValues checks the direct float64 path against
// the float32 output of the same decoder, value by value and bit by bit, over
// all packing widths (including the sliding-window widths and constant fields)
// and every E/D zero/non-zero combination.
func TestSimpleDecode64MatchesWidenedValues(t *testing.T) {
	scales := []struct {
		r    float32
		e, d int16
	}{
		{0, 0, 0},
		{273.15, -3, 2},
		{-41.5, 2, 0},
		{0.5, 0, 3},
		{1e-3, 5, -2},
	}
	for _, bits := range []int{0, 1, 5, 8, 10, 12, 16, 17, 24, 31, 32} {
		n := 100003 // crosses several cancelChunk boundaries
		if bits == 0 {
			n = 2048
		}
		var payload []byte
		if bits > 0 {
			payload = make([]byte, (n*bits+7)/8)
			for i := range payload {
				payload[i] = byte(i*73 + 19)
			}
		}
		for _, sc := range scales {
			p := SimplePacking{R: sc.r, E: sc.e, D: sc.d, Bits: uint8(bits), OrigType: uint8(bits & 1)}
			got32, err := simpleDecodeContext(context.Background(), p, payload, n)
			if err != nil {
				t.Fatalf("bits=%d %+v: simpleDecodeContext: %v", bits, p, err)
			}
			got64, err := simpleDecode64Context(context.Background(), p, payload, n)
			if err != nil {
				t.Fatalf("bits=%d %+v: simpleDecode64Context: %v", bits, p, err)
			}
			if len(got64) != len(got32) {
				t.Fatalf("bits=%d %+v: len64=%d len32=%d", bits, p, len(got64), len(got32))
			}
			for i := range got32 {
				want := float64(got32[i])
				if math.Float64bits(got64[i]) != math.Float64bits(want) {
					t.Fatalf("bits=%d %+v: value[%d] = %v (%016x), want %v (%016x)",
						bits, p, i, got64[i], math.Float64bits(got64[i]), want, math.Float64bits(want))
				}
			}
		}
	}
}

func TestSimpleDecode64ErrorParity(t *testing.T) {
	cases := []struct {
		name string
		p    SimplePacking
		data []byte
		n    int
	}{
		{"bad orig type", SimplePacking{R: 1, Bits: 8, OrigType: 2}, make([]byte, 4), 4},
		{"bits too large", SimplePacking{Bits: 33}, make([]byte, 1), 1},
		{"short data", SimplePacking{Bits: 16}, make([]byte, 3), 2},
		{"extra data", SimplePacking{Bits: 8}, make([]byte, 3), 2},
		{"constant field with payload", SimplePacking{Bits: 0}, []byte{1}, 2},
	}
	for _, tc := range cases {
		_, err32 := simpleDecodeContext(context.Background(), tc.p, tc.data, tc.n)
		_, err64 := simpleDecode64Context(context.Background(), tc.p, tc.data, tc.n)
		if err32 == nil || err64 == nil {
			t.Fatalf("%s: err32=%v err64=%v, want both non-nil", tc.name, err32, err64)
		}
		if err32.Error() != err64.Error() {
			t.Fatalf("%s: err32=%q err64=%q", tc.name, err32, err64)
		}
	}
}

func TestSimpleDecode64ContextCancel(t *testing.T) {
	const n = 100000
	p := SimplePacking{R: 1, E: 0, D: 0, Bits: 16}
	data := make([]byte, n*2)
	for i := range data {
		data[i] = byte(i)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if v, err := simpleDecode64Context(ctx, p, data, n); v != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled: got (%d vals, %v), want (nil, context.Canceled)", len(v), err)
	}
	for trip := 2; trip <= 4; trip++ {
		tc := &tripCtxPack{Context: context.Background(), tripA: trip}
		if v, err := simpleDecode64Context(tc, p, data, n); v != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("trip=%d: got (%d vals, %v), want (nil, context.Canceled)", trip, len(v), err)
		}
	}
}
