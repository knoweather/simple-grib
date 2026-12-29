package grib_test

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"testing"
	"time"

	grib "github.com/knoweather/simple-grib"
)

// countCtx counts Err() polls while never canceling.
type countCtx struct {
	context.Context
	n int
}

func (c *countCtx) Err() error {
	c.n++
	return nil
}

// tripCtx returns context.Canceled once Err() has been polled tripAt times,
// letting tests exercise a specific checkpoint deterministically.
type tripCtx struct {
	context.Context
	n     int
	tripA int
}

func (c *tripCtx) Err() error {
	c.n++
	if c.n >= c.tripA {
		return context.Canceled
	}
	return nil
}

func openFirstMessage(t *testing.T, rel string) (*grib.File, *grib.Message) {
	t.Helper()
	fl, err := grib.Open(filepath.FromSlash(rel))
	if err != nil {
		t.Fatalf("open %s: %v", rel, err)
	}
	t.Cleanup(func() { _ = fl.Close() })
	m, err := fl.Message(0)
	if err != nil {
		t.Fatalf("Message(0) of %s: %v", rel, err)
	}
	return fl, m
}

func sameFloat32Bits(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if math.Float32bits(a[i]) != math.Float32bits(b[i]) {
			return false
		}
	}
	return true
}

func sameFloat64Bits(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if math.Float64bits(a[i]) != math.Float64bits(b[i]) {
			return false
		}
	}
	return true
}

func TestMessageContextCancel(t *testing.T) {
	fixtures := []struct {
		name string
		path string
	}{
		{"grib2 simple", "testdata/p6-b-xcheck/d1_simple_integers.grib2"},
		{"grib2 complex 5.3", "testdata/p6-b-xcheck/a1_cplx53_order2.grib2"},
		{"grib2 CCSDS 5.42", "testdata/p6-b-xcheck/c2_ccsds_bits16.grib2"},
		{"grib1 simple float64", "testdata/step-range/g1_ecmwf_3h.grib1"},
	}

	for _, tc := range fixtures {
		t.Run(tc.name, func(t *testing.T) {
			_, m := openFirstMessage(t, tc.path)

			want32, err := m.Values()
			if err != nil {
				t.Fatalf("Values: %v", err)
			}
			want64, err := m.Values64()
			if err != nil {
				t.Fatalf("Values64: %v", err)
			}

			// Uncanceled context output and nil-ctx output match legacy bit for bit.
			for _, ctx := range []context.Context{context.Background(), nil} {
				got32, err := m.ValuesContext(ctx)
				if err != nil || !sameFloat32Bits(got32, want32) {
					t.Fatalf("ValuesContext(%v) mismatch: err=%v", ctx, err)
				}
				got64, err := m.Values64Context(ctx)
				if err != nil || !sameFloat64Bits(got64, want64) {
					t.Fatalf("Values64Context(%v) mismatch: err=%v", ctx, err)
				}
			}

			// Pre-canceled and expired deadline contexts stop at entry.
			pre, cancel := context.WithCancel(context.Background())
			cancel()
			exp, expCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer expCancel()
			for _, tc2 := range []struct {
				ctx  context.Context
				want error
			}{
				{pre, context.Canceled},
				{exp, context.DeadlineExceeded},
			} {
				if v, err := m.ValuesContext(tc2.ctx); v != nil || !errors.Is(err, tc2.want) {
					t.Fatalf("pre-canceled ValuesContext = (%v, %v), want (nil, %v)", v, err, tc2.want)
				}
				if v, err := m.Values64Context(tc2.ctx); v != nil || !errors.Is(err, tc2.want) {
					t.Fatalf("pre-canceled Values64Context = (%v, %v), want (nil, %v)", v, err, tc2.want)
				}
			}

			// Calibrate how many context polls a clean decode makes, then trip
			// every one of them (except the first entry poll) one by one.
			for _, mode := range []string{"32", "64"} {
				counter := &countCtx{Context: context.Background()}
				if mode == "32" {
					if _, err := m.ValuesContext(counter); err != nil {
						t.Fatalf("calibration ValuesContext: %v", err)
					}
				} else {
					if _, err := m.Values64Context(counter); err != nil {
						t.Fatalf("calibration Values64Context: %v", err)
					}
				}
				if counter.n < 3 {
					t.Fatalf("expected at least 3 context polls during decode, got %d", counter.n)
				}
				for k := 2; k <= counter.n; k++ {
					tcctx := &tripCtx{Context: context.Background(), tripA: k}
					var midErr error
					var gotLen32, gotLen64 int
					if mode == "32" {
						var v []float32
						v, midErr = m.ValuesContext(tcctx)
						gotLen32 = len(v)
					} else {
						var v []float64
						v, midErr = m.Values64Context(tcctx)
						gotLen64 = len(v)
					}
					if !errors.Is(midErr, context.Canceled) {
						t.Fatalf("mode=%s tripAt=%d/%d: err = %v, want context.Canceled", mode, k, counter.n, midErr)
					}
					if gotLen32 != 0 || gotLen64 != 0 {
						t.Fatalf("mode=%s tripAt=%d: partial slice returned (len32=%d len64=%d)", mode, k, gotLen32, gotLen64)
					}
				}
			}

			// Retry after all those cancellations must succeed cleanly.
			got32, err := m.Values()
			if err != nil || !sameFloat32Bits(got32, want32) {
				t.Fatalf("Values after cancellation differs: err=%v", err)
			}
			got64, err := m.Values64()
			if err != nil || !sameFloat64Bits(got64, want64) {
				t.Fatalf("Values64 after cancellation differs: err=%v", err)
			}
		})
	}
}
