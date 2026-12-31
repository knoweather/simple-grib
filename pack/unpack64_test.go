package pack

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/knoweather/simple-grib/spec"
)

func testSimpleWalk(t *testing.T, nv int, R float32, E, D int16, bits, origType byte) *spec.Walk {
	t.Helper()
	sec5 := makeSec5(0, uint32(nv), R, E, D, bits, origType)
	def, ok := spec.Template(5, 0)
	if !ok {
		t.Fatal("spec has no def for template 5.0")
	}
	w, err := spec.NewWalk(def, sec5)
	if err != nil {
		t.Fatalf("NewWalk: %v", err)
	}
	return w
}

// TestUnpack64DispatchBuiltins verifies Unpack64 through the registry for the
// templates with a direct float64 path: results must equal float64(v) for the
// float32 values returned by Unpack, including NaN payload-free equality.
func TestUnpack64DispatchBuiltins(t *testing.T) {
	t.Run("simple", func(t *testing.T) {
		payload := []byte{0x01, 0x80, 0xff}
		ctx := &Context{
			TemplateNumber: TemplateSimple,
			Fields:         testSimpleWalk(t, 3, 273.15, -2, 1, 8, 0),
			Data:           payload,
			NumValues:      3,
		}
		want, err := Unpack(ctx)
		if err != nil {
			t.Fatalf("Unpack: %v", err)
		}
		got, err := Unpack64(ctx)
		if err != nil {
			t.Fatalf("Unpack64: %v", err)
		}
		assertWidened(t, got, want)
	})

	t.Run("ieee", func(t *testing.T) {
		sec5 := make([]byte, 16)
		sec5[4] = 5
		copy(sec5[0:4], []byte{0, 0, 0, 16})
		// numberOfValues = 2, template 5.4, precision 1
		sec5[8] = 2
		sec5[10] = 4
		sec5[11] = 1
		def, ok := spec.Template(5, TemplateIEEE)
		if !ok {
			t.Fatal("spec has no def for template 5.4")
		}
		w, err := spec.NewWalk(def, sec5)
		if err != nil {
			t.Fatalf("NewWalk: %v", err)
		}
		payload := []byte{0x40, 0x49, 0x0f, 0xdb, 0xbf, 0x80, 0x00, 0x00}
		ctx := &Context{TemplateNumber: TemplateIEEE, Fields: w, Data: payload, NumValues: 2}
		want, err := Unpack(ctx)
		if err != nil {
			t.Fatalf("Unpack: %v", err)
		}
		got, err := Unpack64(ctx)
		if err != nil {
			t.Fatalf("Unpack64: %v", err)
		}
		assertWidened(t, got, want)
	})
}

func assertWidened(t *testing.T, got []float64, want32 []float32) {
	t.Helper()
	if len(got) != len(want32) {
		t.Fatalf("len64=%d, len32=%d", len(got), len(want32))
	}
	for i := range want32 {
		w := float64(want32[i])
		if math.Float64bits(got[i]) != math.Float64bits(w) {
			t.Fatalf("value[%d] = %v (%016x), want %v (%016x)", i, got[i], math.Float64bits(got[i]), w, math.Float64bits(w))
		}
	}
}

// wideningOnlyUnpacker satisfies Unpacker but not Unpacker64, exercising the
// fallback widening path of Unpack64.
type wideningOnlyUnpacker struct{}

func (wideningOnlyUnpacker) Name() string { return "test widening-only" }

func (wideningOnlyUnpacker) Unpack(ctx *Context) ([]float32, error) {
	return []float32{1.5, -2.25, float32(math.Inf(1))}, nil
}

// freeTestTemplate returns an unregistered template number in a private range
// so repeated runs (-count>1) do not collide with other tests' registrations.
func freeTestTemplate() int {
	for n := 60000; n < 65000; n++ {
		if _, ok := registry[n]; !ok {
			return n
		}
	}
	panic("pack: no free test template number")
}

func TestUnpack64FallbackAndErrors(t *testing.T) {
	tmpl := freeTestTemplate()
	registry[tmpl] = wideningOnlyUnpacker{}
	defer delete(registry, tmpl)

	got, err := Unpack64(&Context{TemplateNumber: tmpl})
	if err != nil {
		t.Fatalf("Unpack64 fallback: %v", err)
	}
	assertWidened(t, got, []float32{1.5, -2.25, float32(math.Inf(1))})

	if _, err := Unpack64(nil); err == nil {
		t.Fatal("Unpack64(nil) = nil error")
	}
	unknown := freeTestTemplate()
	if _, err := Unpack64(&Context{TemplateNumber: unknown}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unknown template error = %v, want ErrUnsupported", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Unpack64(&Context{TemplateNumber: tmpl, Context: ctx}); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled error = %v, want context.Canceled", err)
	}
}
