package grib_test

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"testing"

	grib "github.com/knoweather/simple-grib"
)

// TestValues64MatchesWidenedValues checks that Values64 equals float64(v) for
// each v from Values across all supported GRIB2 data representation templates
// (simple, IEEE, complex 5.2/5.3, CCSDS) and bitmap fields.
func TestValues64MatchesWidenedValues(t *testing.T) {
	fixtures := []string{
		"testdata/p6-b-xcheck/d1_simple_integers.grib2",
		"testdata/p6-b-xcheck/d2_simple_decimals.grib2",
		"testdata/p6-b-xcheck/d3_simple_constant.grib2",
		"testdata/p6-b-xcheck/d4_ieee_extremes.grib2",
		"testdata/p6-b-xcheck/a1_cplx53_order2.grib2",
		"testdata/p6-b-xcheck/b1_cplx52_mixed.grib2",
		"testdata/p6-b-xcheck/c2_ccsds_bits16.grib2",
		"testdata/p6-a-xcheck/p6a_bitmap.grib2",
	}
	for _, rel := range fixtures {
		t.Run(filepath.Base(rel), func(t *testing.T) {
			f, err := grib.Open(filepath.FromSlash(rel))
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			defer f.Close()
			seen := 0
			for m, err := range f.Messages() {
				if err != nil {
					t.Fatalf("message: %v", err)
				}
				v32, err := m.Values()
				if err != nil {
					t.Fatalf("msg %d Values: %v", m.Index(), err)
				}
				v64, err := m.Values64()
				if err != nil {
					t.Fatalf("msg %d Values64: %v", m.Index(), err)
				}
				if len(v64) != len(v32) {
					t.Fatalf("msg %d: len64=%d len32=%d", m.Index(), len(v64), len(v32))
				}
				for i := range v32 {
					want := float64(v32[i])
					if math.Float64bits(v64[i]) != math.Float64bits(want) {
						t.Fatalf("msg %d value[%d] = %v (%016x), want %v (%016x)",
							m.Index(), i, v64[i], math.Float64bits(v64[i]), want, math.Float64bits(want))
					}
				}
				seen++
			}
			if seen == 0 {
				t.Fatal("no messages in fixture")
			}
		})
	}
}

func TestValues64ContextCancelAndRetry(t *testing.T) {
	_, m := openFirstMessage(t, "testdata/p6-b-xcheck/d1_simple_integers.grib2")
	want, err := m.Values64()
	if err != nil {
		t.Fatalf("Values64: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := m.Values64Context(ctx); got != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled = (%d vals, %v), want (nil, context.Canceled)", len(got), err)
	}

	// Cancel after a deterministic number of Err() polls so the cancel lands
	// inside the decoder when the payload is big enough.
	for trip := 2; trip <= 5; trip++ {
		tc := &tripCtx{Context: context.Background(), tripA: trip}
		got, err := m.Values64Context(tc)
		if err == nil {
			// Too few checkpoints for this small field; fine.
			if !sameFloat64Bits(got, want) {
				t.Fatal("Values64Context output differs from Values64")
			}
			continue
		}
		if !errors.Is(err, context.Canceled) || got != nil {
			t.Fatalf("trip=%d: got (%d vals, %v), want (nil, context.Canceled)", trip, len(got), err)
		}
	}

	if got, err := m.Values64(); err != nil || !sameFloat64Bits(got, want) {
		t.Fatalf("retry after cancel: err=%v", err)
	}
}
