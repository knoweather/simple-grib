package grib1

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// TestUnpackBDSValuesMatches64 checks that the stats-free float32 and float64
// unpackers agree with the stats-accumulating unpacker on every element.
func TestUnpackBDSValuesMatches64(t *testing.T) {
	rng := rand.New(rand.NewSource(987654))
	for _, bits := range []int{0, 1, 5, 8, 12, 16, 21, 32} {
		const n = 70000 // crosses two 32768 chunk boundaries
		payload := make([]byte, (n*bits+7)/8)
		for i := range payload {
			payload[i] = byte(rng.Intn(256))
		}
		d := &Data{BinaryScale: 3, Reference: 123.5, BitsPerValue: bits, Payload: payload}
		want, _, err := d.unpack(n, 2)
		if err != nil {
			t.Fatalf("bits=%d unpack: %v", bits, err)
		}
		got64, err := unpackBDSValues[float64](context.Background(), d, n, 2)
		if err != nil {
			t.Fatalf("bits=%d float64: %v", bits, err)
		}
		got32, err := unpackBDSValues[float32](context.Background(), d, n, 2)
		if err != nil {
			t.Fatalf("bits=%d float32: %v", bits, err)
		}
		for i := 0; i < n; i++ {
			if math.Float64bits(got64[i]) != math.Float64bits(want[i]) {
				t.Fatalf("bits=%d value[%d] float64 mismatch", bits, i)
			}
			if math.Float32bits(got32[i]) != math.Float32bits(float32(want[i])) {
				t.Fatalf("bits=%d value[%d] float32 mismatch: %v vs %v", bits, i, got32[i], float32(want[i]))
			}
		}
	}
}

// TestConcurrentValuesOnSameMessage exercises lazy metadata caching from
// multiple goroutines on one Message (run with -race).
func TestConcurrentValuesOnSameMessage(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "testdata", "step-range", "g1_ecmwf_3h.grib1"))
	if err != nil {
		t.Skipf("sample unavailable: %v", err)
	}
	m, err := Parse(0, 0, raw)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := m.Values64()
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for it := 0; it < 5; it++ {
				v64, err := m.Values64Context(context.Background())
				if err != nil || len(v64) != len(ref) {
					errs <- err
					return
				}
				v32, err := m.ValuesContext(context.Background())
				if err != nil || len(v32) != len(ref) {
					errs <- err
					return
				}
				for i := range ref {
					if v64[i] != ref[i] {
						errs <- fmt.Errorf("value mismatch in concurrent read")
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent decode error: %v", err)
		}
	}
}
