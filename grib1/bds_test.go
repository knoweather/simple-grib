package grib1

import (
	"context"
	"errors"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/knoweather/simple-grib/internal/octetio"
)

// referenceUnpack is the original per-bit decoder, kept as the oracle for the
// fast unpack paths.
func referenceUnpack(d *Data, n, decimalScale int) ([]float64, error) {
	out := make([]float64, n)
	if d.BitsPerValue == 0 {
		v := d.Reference * math.Pow(10, float64(-decimalScale))
		for i := range out {
			out[i] = v
		}
		return out, nil
	}
	binScale := math.Pow(2, float64(d.BinaryScale))
	decScale := math.Pow(10, float64(-decimalScale))
	br := octetio.NewBitReader(d.Payload)
	for i := 0; i < n; i++ {
		x, err := br.ReadU(d.BitsPerValue)
		if err != nil {
			return nil, err
		}
		out[i] = (d.Reference + float64(x)*binScale) * decScale
	}
	return out, nil
}

func scanStats(v []float64) Stats {
	s := Stats{Count: len(v)}
	if len(v) == 0 {
		return s
	}
	s.Min = math.Inf(1)
	s.Max = math.Inf(-1)
	var sum float64
	var n int
	for _, x := range v {
		if math.IsNaN(x) {
			s.NaNCount++
			continue
		}
		if x < s.Min {
			s.Min = x
		}
		if x > s.Max {
			s.Max = x
		}
		sum += x
		n++
	}
	if n == 0 {
		s.Min, s.Max, s.Mean = 0, 0, 0
		return s
	}
	s.Mean = sum / float64(n)
	return s
}

func sameFloat(a, b float64) bool {
	if math.IsNaN(a) && math.IsNaN(b) {
		return true
	}
	return math.Float64bits(a) == math.Float64bits(b)
}

func sameStats(a, b Stats) bool {
	return a.Count == b.Count && a.NaNCount == b.NaNCount &&
		sameFloat(a.Min, b.Min) && sameFloat(a.Max, b.Max) && sameFloat(a.Mean, b.Mean)
}

// TestUnpackMatchesPerBitReader covers every bit width with a field long enough
// to span many bytes and window refills, including arbitrary trailing bytes.
func TestUnpackMatchesPerBitReader(t *testing.T) {
	rng := rand.New(rand.NewSource(20261222))
	scales := []struct {
		e   int
		d   int
		ref float64
	}{
		{0, 0, 0},
		{0, 0, 100},
		{-3, 2, 273.15},
		{5, -1, -50.25},
		{3, 3, 1e-4},
	}
	const n = 137
	for bits := 1; bits <= 32; bits++ {
		t.Run(strconv.Itoa(bits), func(t *testing.T) {
			for _, sc := range scales {
				payload := make([]byte, (n*bits+7)/8+2)
				for i := range payload {
					payload[i] = byte(rng.Intn(256))
				}
				d := &Data{BinaryScale: sc.e, Reference: sc.ref, BitsPerValue: bits, Payload: payload}
				got, st, err := d.unpack(n, sc.d)
				if err != nil {
					t.Fatalf("unpack: %v", err)
				}
				want, err := referenceUnpack(d, n, sc.d)
				if err != nil {
					t.Fatalf("reference: %v", err)
				}
				for i := range want {
					if !sameFloat(got[i], want[i]) {
						t.Fatalf("bits=%d scale=%+v value[%d] = %v, want %v", bits, sc, i, got[i], want[i])
					}
				}
				if ws := scanStats(want); !sameStats(st, ws) {
					t.Fatalf("bits=%d scale=%+v stats = %+v, want %+v", bits, sc, st, ws)
				}
			}
		})
	}
}

// TestUnpackTruncatedPayload checks the error location and text still match the
// per-bit reader: value 6 starts at bit 72 of 80, leaving 8 of the 12 bits.
func TestUnpackTruncatedPayload(t *testing.T) {
	d := &Data{BitsPerValue: 12, Payload: make([]byte, 10)}
	_, _, err := d.unpack(10, 0)
	if err == nil {
		t.Fatal("expected an error for a short payload")
	}
	want := "grib1: section 4: reading coded value 6 of 10: octetio: BitReader.ReadU: need 12 bits, only 8 remain"
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

// TestUnpackStatsWithNaN exercises binary scale factors whose 2^E overflows to
// +Inf, so 0*Inf produces NaN values inside the decode loop.
func TestUnpackStatsWithNaN(t *testing.T) {
	d := &Data{BinaryScale: 2000, Reference: 0, BitsPerValue: 8, Payload: []byte{0, 1, 0, 2}}
	vals, st, err := d.unpack(4, 0)
	if err != nil {
		t.Fatalf("unpack: %v", err)
	}
	if ws := scanStats(vals); !sameStats(st, ws) {
		t.Fatalf("mixed stats = %+v, want %+v", st, ws)
	}
	if st.NaNCount != 2 || st.Mean != math.Inf(1) {
		t.Fatalf("unexpected mixed stats: %+v", st)
	}

	// All NaNs: Min/Max/Mean are zero, NaNCount equals Count.
	d.Payload = []byte{0, 0, 0, 0}
	vals, st, err = d.unpack(4, 0)
	if err != nil {
		t.Fatalf("unpack: %v", err)
	}
	if ws := scanStats(vals); !sameStats(st, ws) {
		t.Fatalf("all-NaN stats = %+v, want %+v", st, ws)
	}
	if st.NaNCount != 4 || st.Min != 0 || st.Max != 0 || st.Mean != 0 {
		t.Fatalf("unexpected all-NaN stats: %+v", st)
	}
}

// TestValues64WithStatsMatchesScan covers bitmap expansion (NaN gaps) and a
// constant field at the message level.
func TestValues64WithStatsMatchesScan(t *testing.T) {
	gds := gdsLatLon(2, 2, 10, 20, 5, 25, 5, 5, 0)

	bms := bmsAllPresent(4)
	bms[6] = 0xA0 // points 0 and 2 present
	msg := buildMessage(t, pdsOpts{param: 11, levelType: 100, level: 500, flags: pdsFlagGDS | pdsFlagBMS},
		gds, bms, bdsSimple(8, 0, ibmOf(0), []uint32{7, 9}))
	m, err := Parse(0, 0, msg)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	vals, st, err := m.Values64WithStats()
	if err != nil {
		t.Fatalf("Values64WithStats: %v", err)
	}
	if ws := scanStats(vals); !sameStats(st, ws) {
		t.Fatalf("bitmap stats = %+v, want %+v", st, ws)
	}
	if st.Count != 4 || st.NaNCount != 2 || st.Min != 7 || st.Max != 9 || st.Mean != 8 {
		t.Fatalf("unexpected bitmap stats: %+v", st)
	}

	// Constant field.
	msg = buildMessage(t, pdsOpts{param: 11, levelType: 100, level: 500, flags: pdsFlagGDS},
		gds, nil, bdsSimple(0, 0, ibmOf(273.15), nil))
	m, err = Parse(0, 0, msg)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	vals, st, err = m.Values64WithStats()
	if err != nil {
		t.Fatalf("Values64WithStats: %v", err)
	}
	if ws := scanStats(vals); !sameStats(st, ws) {
		t.Fatalf("constant stats = %+v, want %+v", st, ws)
	}
	if st.Count != 4 || st.NaNCount != 0 || st.Min != st.Max || st.Min != st.Mean {
		t.Fatalf("unexpected constant stats: %+v", st)
	}
}

// TestRealFileStats checks the optimized decode against a separate scan on the
// checked-in ECMWF GRIB1 sample.
func TestRealFileStats(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "testdata", "step-range", "g1_ecmwf_3h.grib1"))
	if err != nil {
		t.Fatalf("read sample: %v", err)
	}
	m, err := Parse(0, 0, b)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	vals, st, err := m.Values64WithStats()
	if err != nil {
		t.Fatalf("Values64WithStats: %v", err)
	}
	if len(vals) != 40913 {
		t.Fatalf("len(values) = %d, want 40913", len(vals))
	}
	if ws := scanStats(vals); !sameStats(st, ws) {
		t.Fatalf("stats = %+v, want %+v", st, ws)
	}
}

// TestUnpackContextChunkBoundaries verifies the chunked context loop produces
// bit-identical values and stats to unpack (sliding-window state spans chunks).
func TestUnpackContextChunkBoundaries(t *testing.T) {
	const n = 100000
	for _, bits := range []int{0, 8, 12, 16, 32} {
		payload := make([]byte, (n*bits+7)/8)
		for i := range payload {
			payload[i] = byte((i*29 + 7) & 0xff)
		}
		d := &Data{BinaryScale: -2, Reference: 1.5, BitsPerValue: bits, Payload: payload}
		want, wst, err := d.unpack(n, 1)
		if err != nil {
			t.Fatalf("unpack bits=%d: %v", bits, err)
		}
		got, gst, err := d.unpackContext(context.Background(), n, 1)
		if err != nil {
			t.Fatalf("unpackContext bits=%d: %v", bits, err)
		}
		if !sameStats(gst, wst) {
			t.Fatalf("bits=%d stats differ: %+v vs %+v", bits, gst, wst)
		}
		for i := range want {
			if !sameFloat(got[i], want[i]) {
				t.Fatalf("bits=%d value[%d] differs", bits, i)
			}
		}
	}

	d := &Data{BinaryScale: -2, Reference: 1.5, BitsPerValue: 12, Payload: make([]byte, (n*12+7)/8)}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := d.unpackContext(ctx, n, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled unpackContext err = %v, want context.Canceled", err)
	}
}
