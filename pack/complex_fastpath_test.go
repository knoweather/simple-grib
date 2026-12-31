package pack

import (
	"context"
	"math"
	"math/rand"
	"runtime"
	"testing"
)

type testBitWriter struct {
	b []byte
	n int
}

func (w *testBitWriter) put(v uint64, bits int) {
	for i := bits - 1; i >= 0; i-- {
		if (v>>uint(i))&1 != 0 {
			w.b[w.n/8] |= 1 << (7 - uint(w.n%8))
		}
		w.n++
	}
}

func (w *testBitWriter) alignByte() {
	for w.n%8 != 0 {
		w.n++
	}
}

// buildComplexPayload packs a template 5.2/5.3 section 7 payload with the given
// per-group widths and lengths, returning the payload and total value count.
func buildComplexPayload(rng *rand.Rand, bpv int, widths, lengths []int, p ComplexPacking) ([]byte, int) {
	ng := len(widths)
	bw := int(p.BitsGroupWidths)
	bl := int(p.BitsScaledLens)
	w := &testBitWriter{b: make([]byte, 1<<20)}
	order := int(p.OrderSpatialDiff)
	noed := int(p.OctetsExtraDesc) * 8

	for i := 0; i < order; i++ {
		w.put(uint64(5+i*3), noed)
	}
	if order > 0 {
		w.put(0, 1) // bias sign
		w.put(2, noed-1)
	}
	for i := 0; i < ng; i++ {
		v := uint64(0)
		if bpv > 0 {
			v = uint64(rng.Int63n(int64(uint64(1) << uint(bpv))))
		}
		w.put(v, bpv)
	}
	w.alignByte()
	for i := 0; i < ng; i++ {
		w.put(uint64(widths[i]-int(p.RefGroupWidths)), bw)
	}
	w.alignByte()
	for i := 0; i < ng; i++ {
		if i < ng-1 {
			w.put(uint64((lengths[i]-int(p.RefGroupLengths))/int(p.LenIncrement)), bl)
		} else {
			w.put(3, bl) // last group uses TrueLastLen
		}
	}
	w.alignByte()
	total := 0
	for i := 0; i < ng; i++ {
		wi := widths[i]
		for j := 0; j < lengths[i]; j++ {
			v := uint64(0)
			if wi > 0 {
				v = uint64(rng.Int63n(int64(uint64(1)<<uint(min(wi, 20))))) & (uint64(1)<<uint(wi) - 1)
			}
			w.put(v, wi)
		}
		total += lengths[i]
	}
	w.alignByte()
	return w.b[:w.n/8], total
}

func TestComplexFastPathMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(20261231))
	cases := 0
	for _, order := range []int{0, 1, 2} {
		tmpl := TemplateComplexPlain
		if order > 0 {
			tmpl = TemplateComplex
		}
		for _, bpv := range []int{0, 1, 7, 8, 12, 16, 24, 32} {
			for _, gw := range []int{0, 3, 11, 24, 32} {
				refW := max(0, gw-4)
				bw := 6
				p := ComplexPacking{
					R:                float32(rng.Float64()*100 - 20),
					B:                int16(rng.Intn(9) - 4),
					D:                int16(rng.Intn(7) - 3),
					BitsPerVal:       uint8(bpv),
					OrigType:         0,
					MissingMgmt:      0,
					RefGroupWidths:   uint8(refW),
					BitsGroupWidths:  uint8(bw),
					BitsScaledLens:   8,
					RefGroupLengths:  8,
					LenIncrement:     3,
					TrueLastLen:      13,
					OrderSpatialDiff: uint8(order),
				}
				if order > 0 {
					p.OctetsExtraDesc = 2
				}
				const ng = 9
				widths := make([]int, ng)
				lengths := make([]int, ng)
				for i := 0; i < ng; i++ {
					widths[i] = min(32, refW+gw)
					if i < ng-1 {
						lengths[i] = int(p.RefGroupLengths) + rng.Intn(4)*int(p.LenIncrement)
					} else {
						lengths[i] = 13
					}
				}
				p.NumGroups = ng
				data, totalVals := buildComplexPayload(rng, bpv, widths, lengths, p)

				got, err := complexDecodeContext(context.Background(), tmpl, p, data, totalVals)
				if err != nil {
					t.Fatalf("order=%d bpv=%d gw=%d: fast decode error: %v", order, bpv, gw, err)
				}
				want, err := complexDecodeRef(tmpl, p, data, totalVals)
				if err != nil {
					t.Fatalf("order=%d bpv=%d gw=%d: ref decode error: %v", order, bpv, gw, err)
				}
				assertSameFloat32Slice(t, got, want)

				for _, tc := range []struct {
					name string
					data []byte
					n    int
				}{
					{"truncated-1B", data[:max(0, len(data)-1)], totalVals},
					{"truncated-half", data[:len(data)/2], totalVals},
					{"wrong-count", data, totalVals + 5},
					{"empty-payload", data[:0], totalVals},
				} {
					gv, gerr := complexDecodeContext(context.Background(), tmpl, p, tc.data, tc.n)
					wv, werr := complexDecodeRef(tmpl, p, tc.data, tc.n)
					if (gerr == nil) != (werr == nil) {
						t.Fatalf("order=%d bpv=%d %s: fast err=%v vs ref err=%v", order, bpv, tc.name, gerr, werr)
					}
					if gerr != nil && gerr.Error() != werr.Error() {
						t.Fatalf("order=%d bpv=%d %s: error text mismatch:\n fast: %v\n ref:  %v", order, bpv, tc.name, gerr, werr)
					}
					if gerr == nil {
						assertSameFloat32Slice(t, gv, wv)
					}
				}
				cases++
			}
		}
	}
	t.Logf("checked %d parameter combinations plus 4 malformed variants each", cases)
}

func assertSameFloat32Slice(t *testing.T, got, want []float32) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("length mismatch %d vs %d", len(got), len(want))
	}
	for i := range got {
		if math.Float32bits(got[i]) != math.Float32bits(want[i]) {
			t.Fatalf("value[%d] = %v (%x), want %v (%x)", i, got[i], math.Float32bits(got[i]), want[i], math.Float32bits(want[i]))
		}
	}
}

func TestComplexFastPathRejectsAbsurdGroupCount(t *testing.T) {
	p := ComplexPacking{
		NumGroups:        ^uint32(0),
		RefGroupLengths:  ^uint32(0),
		TrueLastLen:      0,
		OrderSpatialDiff: 0,
	}
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("complexDecodeContext panicked on hostile NG: %v", r)
		}
	}()
	got, err := complexDecodeContext(context.Background(), TemplateComplexPlain, p, make([]byte, 32), 100)
	if err == nil {
		t.Fatalf("expected error for absurd NumGroups, got %d values", len(got))
	}
}

// FuzzComplexDecode feeds arbitrary payloads and header fields to the fast
// complex decoder: malformed input must return an error, never panic or hang.
func FuzzComplexDecode(f *testing.F) {
	if runtime.GOOS == "js" {
		f.Skip("fuzzing needs the host toolchain")
	}
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8}, uint8(0), uint8(3), uint8(12), uint8(6), uint8(8))
	f.Add(make([]byte, 64), uint8(2), uint8(4), uint8(16), uint8(5), uint8(7))
	f.Fuzz(func(t *testing.T, data []byte, order, ng, bpv, bw, bl uint8) {
		if len(data) > 1<<20 {
			return
		}
		o := int(order % 3)
		p := ComplexPacking{
			R:                float32(len(data)),
			B:                int16(bpv%9) - 4,
			D:                int16(bl%7) - 3,
			BitsPerVal:       bpv % 33,
			NumGroups:        uint32(ng%8) + 1,
			BitsGroupWidths:  min(bw, 8),
			RefGroupLengths:  1,
			LenIncrement:     1,
			TrueLastLen:      uint32(ng%12) + 1,
			BitsScaledLens:   min(bl, 8),
			OrderSpatialDiff: uint8(o),
		}
		if o > 0 {
			p.OctetsExtraDesc = 1
		}
		tmpl := TemplateComplexPlain
		if o > 0 {
			tmpl = TemplateComplex
		}
		nv := min(len(data)*2, 2_000_000)
		if nv < 1 {
			nv = 1
		}
		vals, err := complexDecodeContext(context.Background(), tmpl, p, data, nv)
		if err == nil && len(vals) != nv {
			t.Fatalf("decoded %d values, want %d", len(vals), nv)
		}
	})
}

func TestComplexFastPathZeroWidthHugeLengthNoOOM(t *testing.T) {
	p := ComplexPacking{
		NumGroups:       2,
		BitsPerVal:      0,
		BitsGroupWidths: 8,
		BitsScaledLens:  8,
		RefGroupWidths:  0,
		RefGroupLengths: 1,
		LenIncrement:    255,
		TrueLastLen:     13,
	}
	// widths (2 bytes, all 0 -> wi=0), scaled lengths (0xff, 0xff -> 65026 values).
	data := []byte{0, 0, 0xff, 0xff}
	vals, err := complexDecodeContext(context.Background(), TemplateComplexPlain, p, data, 100)
	if err == nil {
		t.Fatalf("expected count-mismatch error, got %d values", len(vals))
	}
	want := "pack: template 2: group lengths sum to 65039 values but numberOfValues = 100"
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
}
