package grib_test

import (
	"bytes"
	"context"
	"math"
	"os"
	"sync"
	"testing"

	grib "github.com/knoweather/simple-grib"
)

// TestColdOnceConcurrentInit hammers the lazy metadata caches (root Message
// valOnce and grib1 Message metaOnce) with concurrent first-time Values calls
// on the same fresh Message object. Run under -race; every result must match
// the sequential reference bit for bit.
func TestColdOnceConcurrentInit(t *testing.T) {
	files := []string{
		"testdata/p6-a-xcheck/p6a_bitmap.grib2",
		"testdata/gribw-xcheck/complex_52_t850_real.grib2",
		"testdata/step-range/g1_ecmwf_3h.grib1",
		"testdata/p7-a-multifield/jma_gpv_0p5deg_p1000.grib2",
	}
	const workers = 16
	const rounds = 8

	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		// Sequential reference from an independent open.
		refFile, err := grib.OpenReader(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			t.Fatalf("open %s: %v", path, err)
		}
		refMsg, err := refFile.Message(0)
		if err != nil {
			refFile.Close()
			t.Fatalf("message %s: %v", path, err)
		}
		refVals, err := refMsg.Values()
		if err != nil {
			refFile.Close()
			t.Fatalf("reference values %s: %v", path, err)
		}
		refFile.Close()

		for r := 0; r < rounds; r++ {
			f, err := grib.OpenReader(bytes.NewReader(raw), int64(len(raw)))
			if err != nil {
				t.Fatalf("open %s: %v", path, err)
			}
			m, err := f.Message(0)
			if err != nil {
				f.Close()
				t.Fatalf("message %s: %v", path, err)
			}

			start := make(chan struct{})
			results := make([][]float32, workers)
			errs := make([]error, workers)
			var wg sync.WaitGroup
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func(w int) {
					defer wg.Done()
					<-start
					switch w % 3 {
					case 0:
						results[w], errs[w] = m.Values()
					case 1:
						results[w], errs[w] = m.ValuesContext(context.Background())
					case 2:
						v64, err := m.Values64()
						if err == nil {
							results[w] = make([]float32, len(v64))
							for i, x := range v64 {
								results[w][i] = float32(x)
							}
						}
						errs[w] = err
					}
				}(w)
			}
			close(start)
			wg.Wait()
			f.Close()

			for w := 0; w < workers; w++ {
				if errs[w] != nil {
					t.Fatalf("%s round %d worker %d: %v", path, r, w, errs[w])
				}
				if len(results[w]) != len(refVals) {
					t.Fatalf("%s round %d worker %d: len %d != %d", path, r, w, len(results[w]), len(refVals))
				}
				for i := range refVals {
					if math.Float32bits(results[w][i]) != math.Float32bits(refVals[i]) {
						t.Fatalf("%s round %d worker %d idx %d: %v != %v", path, r, w, i, results[w][i], refVals[i])
					}
				}
			}
		}
	}
}
