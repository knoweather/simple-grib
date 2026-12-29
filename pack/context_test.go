package pack

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
)

type countCtxPack struct {
	context.Context
	n int
}

func (c *countCtxPack) Err() error {
	c.n++
	return nil
}

type tripCtxPack struct {
	context.Context
	n     int
	tripA int
}

func (c *tripCtxPack) Err() error {
	c.n++
	if c.n >= c.tripA {
		return context.Canceled
	}
	return nil
}

// TestSimpleDecodeContextChunkBoundaries crosses the 32768-value chunk size
// with widths 12 (sliding window state spans chunks) and 16/32/0.
func TestSimpleDecodeContextChunkBoundaries(t *testing.T) {
	const n = 100000
	for _, bits := range []int{0, 8, 12, 16, 32} {
		data := make([]byte, (n*bits+7)/8)
		for i := range data {
			data[i] = byte((i*37 + 11) & 0xff)
		}
		p := SimplePacking{R: 273.15, E: -2, D: 1, Bits: uint8(bits), OrigType: 0}
		if bits == 0 {
			p.R = 42
		}
		want, err := simpleDecode(p, data, n)
		if err != nil {
			t.Fatalf("simpleDecode bits=%d: %v", bits, err)
		}
		got, err := simpleDecodeContext(context.Background(), p, data, n)
		if err != nil {
			t.Fatalf("simpleDecodeContext bits=%d: %v", bits, err)
		}
		for i := range want {
			if math.Float32bits(got[i]) != math.Float32bits(want[i]) {
				t.Fatalf("bits=%d value[%d] = %v, want %v", bits, i, got[i], want[i])
			}
		}
	}
}

func TestJPCDecodeSamplesContextCancel(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "testdata", "p7-3-j2k", "f07.j2k"))
	if err != nil {
		t.Fatalf("read j2k: %v", err)
	}
	want, w0, h0, prec0, err := jpcDecodeSamples(data)
	if err != nil {
		t.Fatalf("jpcDecodeSamples: %v", err)
	}
	got, w, h, prec, err := jpcDecodeSamplesContext(context.Background(), data)
	if err != nil || w != w0 || h != h0 || prec != prec0 {
		t.Fatalf("jpcDecodeSamplesContext metadata mismatch: err=%v", err)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sample[%d] = %d, want %d", i, got[i], want[i])
		}
	}

	// Pre-canceled via public Unpack entry (template 5.40).
	wk := walk540(t, sec5_40(0, 273.15, 0, 0, 0, 0, 0))
	pre, cancel := context.WithCancel(context.Background())
	cancel()
	if out, err := Unpack(&Context{TemplateNumber: TemplateJPEG2000, Fields: wk, Data: data, NumValues: len(want), Context: pre}); out != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled JPC Unpack = (%v, %v), want (nil, Canceled)", len(out), err)
	}

	counter := &countCtxPack{Context: context.Background()}
	if _, _, _, _, err := jpcDecodeSamplesContext(counter, data); err != nil {
		t.Fatalf("calibration: %v", err)
	}
	if counter.n < 3 {
		t.Fatalf("expected >=3 context checks in JPC decode, got %d", counter.n)
	}
	for k := 2; k <= counter.n; k++ {
		tc := &tripCtxPack{Context: context.Background(), tripA: k}
		samples, _, _, _, err := jpcDecodeSamplesContext(tc, data)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("tripAt=%d/%d: err=%v, want Canceled", k, counter.n, err)
		}
		if samples != nil {
			t.Fatalf("tripAt=%d: partial samples returned", k)
		}
	}
}

type handoffCtx struct {
	context.Context
	calls      int
	target     int
	inChunk    chan struct{}
	cancelDone chan struct{}
}

func (h *handoffCtx) Err() error {
	h.calls++
	if h.calls == h.target {
		close(h.inChunk)
	}
	if h.calls > h.target {
		<-h.cancelDone
	}
	return h.Context.Err()
}

// TestSimpleDecodeRealContextConcurrentCancel exercises the standard library
// context.WithCancel driven from another goroutine at a real mid-loop checkpoint.
func TestSimpleDecodeRealContextConcurrentCancel(t *testing.T) {
	const n = 300000
	p := SimplePacking{R: 0, E: 0, D: 0, Bits: 12, OrigType: 0}
	data := make([]byte, (n*int(p.Bits)+7)/8)
	base, cancel := context.WithCancel(context.Background())
	defer cancel()

	h := &handoffCtx{
		Context:    base,
		target:     2, // 1 = entry poll, 2 = first value-chunk check inside the loop
		inChunk:    make(chan struct{}),
		cancelDone: make(chan struct{}),
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-h.inChunk
		cancel()
		close(h.cancelDone)
	}()

	out, err := simpleDecodeContext(h, p, data, n)
	<-done
	if !errors.Is(err, context.Canceled) || out != nil {
		t.Fatalf("concurrent cancel result = (len=%d, err=%v), want (nil, context.Canceled)", len(out), err)
	}
}
