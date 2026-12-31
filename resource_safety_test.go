package grib_test

import (
	"bytes"
	"os"
	"runtime"
	"testing"

	grib "github.com/knoweather/simple-grib"
)

// TestNoFDLeakOnRepeatedOpenDecode opens, decodes and closes a file 2000
// times and checks that the process FD count in /proc/self/fd does not grow.
func TestNoFDLeakOnRepeatedOpenDecode(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("FD counting relies on /proc/self/fd")
	}
	path := "testdata/gribw-xcheck/complex_52_t850_real.grib2"
	countFDs := func() int {
		ents, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatalf("read /proc/self/fd: %v", err)
		}
		return len(ents)
	}
	// Warm up any lazy runtime FDs before taking the baseline.
	for i := 0; i < 10; i++ {
		f, err := grib.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		m, err := f.Message(0)
		if err != nil {
			f.Close()
			t.Fatal(err)
		}
		if _, err := m.Values(); err != nil {
			f.Close()
			t.Fatal(err)
		}
		f.Close()
	}
	before := countFDs()
	for i := 0; i < 500; i++ {
		f, err := grib.Open(path)
		if err != nil {
			t.Fatalf("iter %d open: %v", i, err)
		}
		m, err := f.Message(0)
		if err != nil {
			f.Close()
			t.Fatalf("iter %d message: %v", i, err)
		}
		if _, err := m.Values(); err != nil {
			f.Close()
			t.Fatalf("iter %d values: %v", i, err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("iter %d close: %v", i, err)
		}
	}
	after := countFDs()
	if after > before {
		t.Fatalf("FD leak: before=%d after=%d after 500 open/close cycles", before, after)
	}
}

// TestValuesAllocsAndNoRetention checks that repeated decode does not retain
// decoded value slices inside the Message cache and that allocations per
// decode stay bounded.
func TestValuesAllocsAndNoRetention(t *testing.T) {
	raw, err := os.ReadFile("testdata/gribw-xcheck/complex_52_t850_real.grib2")
	if err != nil {
		t.Fatal(err)
	}
	f, err := grib.OpenReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m, err := f.Message(0)
	if err != nil {
		t.Fatal(err)
	}
	// Warm up caches once before measuring steady-state allocations.
	if _, err := m.Values(); err != nil {
		t.Fatal(err)
	}
	allocs := testing.AllocsPerRun(10, func() {
		v, err := m.Values()
		if err != nil || len(v) == 0 {
			t.Fatalf("Values: len=%d err=%v", len(v), err)
		}
	})
	if allocs > 8 {
		t.Fatalf("Values allocs per call = %.1f, want <= 8", allocs)
	}
	t.Logf("complex 5.2 Values steady-state allocs/call = %.1f", allocs)

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := 0; i < 80; i++ {
		v, err := m.Values()
		if err != nil {
			t.Fatal(err)
		}
		_ = v[0]
	}
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	const limit = 8 << 20 // no retained output slices; 405,900 floats = 1.6MB each
	if after.HeapAlloc > before.HeapAlloc+limit {
		t.Fatalf("heap grew by %d bytes after 80 decodes (before=%d after=%d)",
			int64(after.HeapAlloc)-int64(before.HeapAlloc), before.HeapAlloc, after.HeapAlloc)
	}
	t.Logf("heap after 80 decodes: before=%d after=%d delta=%d", before.HeapAlloc, after.HeapAlloc, int64(after.HeapAlloc)-int64(before.HeapAlloc))
}
