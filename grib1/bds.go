package grib1

import (
	"context"
	"fmt"
	"math"
)

// Section 4 (BDS) flag bits in the high nibble of octet 4 (WMO table 11; bit 1 = MSB).
const (
	bdsFlagSpectral   = 0x80 // bit 1: spherical harmonics
	bdsFlagComplex    = 0x40 // bit 2: complex/second-order packing
	bdsFlagInteger    = 0x20 // bit 3: values represented as integers
	bdsFlagAdditional = 0x10 // bit 4: additional flag bits at octet 14
)

// Data is the parsed header of section 4 (BDS, binary data section).
type Data struct {
	Flags             uint8   // octet 4 high nibble (WMO table 11)
	BinaryScale       int     // octets 5-6: binary scale factor E (sign-magnitude)
	Reference         float64 // octets 7-10: reference value R (IBM float32)
	BitsPerValue      int     // octet 11
	Payload           []byte  // coded data starting at octet 12
	EncodedUnusedBits int     // unused trailing bits declared in octet 4's low nibble (used to compute the coded value count)
	PackingName       string  // human-readable packing name (only grid_simple is implemented)
}

// parseBDS decodes the section 4 header. It does not decode values; that needs the
// grid point count and bitmap, see unpack.
//
// Octet 4: per the WMO spec the high nibble holds the table 11 flags and the low
// nibble the declared number of unused trailing bits. Only simple packing is
// supported, so a non-zero high nibble is rejected (no nibble-swap retry). The
// declared unused-bit count is used directly in numCodedValues; an inconsistent
// declaration either fails the divisibility check there or disagrees with the
// grid/bitmap value count in Values64.
func parseBDS(sec Section) (*Data, error) {
	r := reader{sec.Data}
	if sec.Length < minBDSLen {
		return nil, fmt.Errorf("grib1: section 4 length %d, want >= %d", sec.Length, minBDSLen)
	}
	flagByte, err := r.u8(4)
	if err != nil {
		return nil, err
	}
	d := &Data{
		Flags:             flagByte & 0xF0,
		EncodedUnusedBits: int(flagByte & 0x0F),
	}

	if d.Flags != 0 {
		return nil, fmt.Errorf("grib1: section 4: unsupported data flags %#02x (%s); only plain grid-point data with simple packing is implemented",
			d.Flags, describeDataFlags(d.Flags))
	}

	if d.BinaryScale, err = r.smag16(5); err != nil {
		return nil, err
	}
	if d.Reference, err = r.ibm32(7); err != nil {
		return nil, err
	}
	bits, err := r.u8(11)
	if err != nil {
		return nil, err
	}
	d.BitsPerValue = int(bits)
	if d.BitsPerValue > 32 {
		return nil, fmt.Errorf("grib1: section 4: bitsPerValue %d out of range [0,32]", d.BitsPerValue)
	}
	if d.Payload, err = r.slice(12, sec.Length-11); err != nil {
		return nil, err
	}
	d.PackingName = "grid_simple"
	return d, nil
}

// describeDataFlags renders the flag bits as readable text for error messages, so
// the caller sees which unsupported feature (spherical harmonics, second-order
// packing,...) the file requested instead of a bare "unsupported".
func describeDataFlags(flags uint8) string {
	var parts []string
	if flags&bdsFlagSpectral != 0 {
		parts = append(parts, "spherical harmonics")
	}
	if flags&bdsFlagComplex != 0 {
		parts = append(parts, "complex/second-order packing")
	}
	if flags&bdsFlagInteger != 0 {
		parts = append(parts, "integer values")
	}
	if flags&bdsFlagAdditional != 0 {
		parts = append(parts, "additional flags at octet 14")
	}
	if len(parts) == 0 {
		return "none"
	}
	out := parts[0]
	for _, p := range parts[1:] {
		out += ", " + p
	}
	return out
}

// numCodedValues computes how many values are encoded in section 4:
//
//	numCoded = (payload bits − unused bits) / bitsPerValue
//
// The payload bit count must cover the whole payload, including the byte appended
// to make the section length even (GRIB1 pads section lengths to a multiple of 2;
// see ecCodes DataG1SimplePacking). Those 8 extra bits fall inside the unused-bit
// count and cancel out, so both sides of the subtraction must use the same ruler.
// For example an ECMWF field with bitsPerValue 12 gives
// (61371×8 − 12)/12 = 40913, exactly the grid's 251×163 points.
//
// bitsPerValue == 0 is legal (constant field): no bits are encoded and the count is
// fixed by the grid or bitmap; -1 signals "count determined externally".
func (d *Data) numCodedValues() (int, error) {
	if d.BitsPerValue == 0 {
		// Constant field: no data bits. At most one pad byte is allowed (the
		// even-length padding of the 11-byte BDS header); encoders vary on
		// whether EncodedUnusedBits counts that pad or leaves it 0.
		if len(d.Payload) > 1 {
			return 0, fmt.Errorf("grib1: section 4: bitsPerValue 0 (constant field) must not carry %d payload bytes (at most one pad byte expected)",
				len(d.Payload))
		}
		return -1, nil
	}
	bits := len(d.Payload)*8 - d.EncodedUnusedBits
	if bits < 0 {
		return 0, fmt.Errorf("grib1: section 4: declares %d unused bits but the payload is only %d bits",
			d.EncodedUnusedBits, len(d.Payload)*8)
	}
	if bits%d.BitsPerValue != 0 {
		return 0, fmt.Errorf("grib1: section 4: payload is %d bits minus %d unused = %d, not a multiple of bitsPerValue %d",
			len(d.Payload)*8, d.EncodedUnusedBits, bits, d.BitsPerValue)
	}
	return bits / d.BitsPerValue, nil
}

// Stats summarizes decoded field values. NaN (missing points produced by
// bitmap expansion, or a value formula that overflows to NaN) is counted in
// NaNCount and excluded from Min/Max/Mean. Count is the number of points in
// the expanded field; with no finite or infinite values, Min/Max/Mean are 0.
type Stats struct {
	Count    int
	Min      float64
	Max      float64
	Mean     float64
	NaNCount int
}

// statAcc is the running accumulator for Stats, updated in the same loop that
// writes decoded values (a separate pass would re-read the whole result array).
type statAcc struct {
	count, nans int
	min, max    float64
	sum         float64
	n           int
}

func newStatAcc() statAcc {
	return statAcc{min: math.Inf(1), max: math.Inf(-1)}
}

func (a *statAcc) add(x float64) {
	// Bitcast round-trip pins x as a materialized value: otherwise inlining lets
	// the FMA-contraction pass on GOAMD64=v3 fuse `sum += x` with the value's
	// multiply, and Mean drifts by 1 ulp from a separate scan of the slice.
	x = math.Float64frombits(math.Float64bits(x))
	a.count++
	if math.IsNaN(x) {
		a.nans++
		return
	}
	if x < a.min {
		a.min = x
	}
	if x > a.max {
		a.max = x
	}
	a.sum += x
	a.n++
}

func (a *statAcc) stats() Stats {
	s := Stats{Count: a.count, NaNCount: a.nans}
	if a.n == 0 {
		return s
	}
	s.Min, s.Max = a.min, a.max
	s.Mean = a.sum / float64(a.n)
	return s
}

// unpack reads n coded values from the simple-packed bit stream (bitmap not
// expanded), converts each X to a physical value with the section 4 formula,
// and accumulates the summary statistics in the same pass:
//
//	Y = (R + X · 2^E) · 10^(−D)
//
// where R is the IBM float32 reference value, E the binary scale factor and D the
// decimal scale factor from the PDS.
//
// The payload length is validated once up front so the value loops need no
// per-value error path. Widths 8/16/32 read whole bytes; every other width uses
// a 64-bit sliding window (one shift and mask per value). The arithmetic
// expression and its evaluation order are unchanged from the per-bit decoder.
const bdsCancelChunk = 32768

func (d *Data) unpack(n int, decimalScale int) ([]float64, Stats, error) {
	return d.unpackContext(context.Background(), n, decimalScale)
}

// unpackContext is unpack with cancellation checks at value-chunk boundaries.
// Values and Stats accumulation keep the exact per-element order of unpack, so
// uncanceled results are bit-identical.
func (d *Data) unpackContext(gctx context.Context, n int, decimalScale int) ([]float64, Stats, error) {
	if gctx == nil {
		gctx = context.Background()
	}
	if err := gctx.Err(); err != nil {
		return nil, Stats{}, fmt.Errorf("grib1: section 4: %w", err)
	}
	out := make([]float64, n)
	acc := newStatAcc()
	if d.BitsPerValue == 0 {
		// constant field: no X values, every point equals R·10^(−D).
		v := d.Reference * math.Pow(10, float64(-decimalScale))
		for base := 0; base < n; base += bdsCancelChunk {
			if err := gctx.Err(); err != nil {
				return nil, Stats{}, fmt.Errorf("grib1: section 4: %w", err)
			}
			end := base + bdsCancelChunk
			if end > n {
				end = n
			}
			for i := base; i < end; i++ {
				out[i] = v
				acc.add(v)
			}
		}
		return out, acc.stats(), nil
	}

	W := d.BitsPerValue
	payload := d.Payload
	if int64(n)*int64(W) > int64(len(payload))*8 {
		// Reproduce the per-bit reader's failure location and message.
		avail := len(payload) * 8
		i := avail / W
		return nil, Stats{}, fmt.Errorf("grib1: section 4: reading coded value %d of %d: octetio: BitReader.ReadU: need %d bits, only %d remain",
			i, n, W, avail-i*W)
	}

	// Hoist the scale factors out of the bit-stream loop to avoid a Pow call per point.
	binScale := math.Pow(2, float64(d.BinaryScale))
	decScale := math.Pow(10, float64(-decimalScale))
	ref := d.Reference

	// Sliding-window state for widths not divisible by 8 (invariant documented
	// in unpack's original wide loop: nbits stays below W+8 <= 40).
	var win uint64
	nbits, pos := 0, 0
	mask := uint64(1)<<uint(W) - 1

	for base := 0; base < n; base += bdsCancelChunk {
		if err := gctx.Err(); err != nil {
			return nil, Stats{}, fmt.Errorf("grib1: section 4: %w", err)
		}
		end := base + bdsCancelChunk
		if end > n {
			end = n
		}
		switch W {
		case 8:
			for i := base; i < end; i++ {
				v := (ref + float64(payload[i])*binScale) * decScale
				out[i] = v
				acc.add(v)
			}
		case 16:
			j := base * 2
			for i := base; i < end; i++ {
				x := uint32(payload[j])<<8 | uint32(payload[j+1])
				j += 2
				v := (ref + float64(x)*binScale) * decScale
				out[i] = v
				acc.add(v)
			}
		case 32:
			j := base * 4
			for i := base; i < end; i++ {
				x := uint32(payload[j])<<24 | uint32(payload[j+1])<<16 | uint32(payload[j+2])<<8 | uint32(payload[j+3])
				j += 4
				v := (ref + float64(x)*binScale) * decScale
				out[i] = v
				acc.add(v)
			}
		default:
			for i := base; i < end; i++ {
				for nbits < W && pos < len(payload) {
					win = win<<8 | uint64(payload[pos])
					pos++
					nbits += 8
				}
				x := uint32((win >> uint(nbits-W)) & mask)
				nbits -= W
				v := (ref + float64(x)*binScale) * decScale
				out[i] = v
				acc.add(v)
			}
		}
	}
	return out, acc.stats(), nil
}

// unpackBDSValues unpacks the simple-packed payload into T (float64 or float32)
// without computing summary statistics. Used by Values/Values64 where stats
// are not requested. Arithmetic order matches unpackContext so float64 results
// are bit-identical and float32 results match float32(v) of the float64 value.
func unpackBDSValues[T ~float64 | ~float32](gctx context.Context, d *Data, n, decimalScale int) ([]T, error) {
	if gctx == nil {
		gctx = context.Background()
	}
	if err := gctx.Err(); err != nil {
		return nil, fmt.Errorf("grib1: section 4: %w", err)
	}
	out := make([]T, n)
	W := d.BitsPerValue
	payload := d.Payload
	if W == 0 {
		v := T(d.Reference * math.Pow(10, float64(-decimalScale)))
		for base := 0; base < n; base += bdsCancelChunk {
			if err := gctx.Err(); err != nil {
				return nil, fmt.Errorf("grib1: section 4: %w", err)
			}
			end := base + bdsCancelChunk
			if end > n {
				end = n
			}
			for i := base; i < end; i++ {
				out[i] = v
			}
		}
		return out, nil
	}
	if int64(n)*int64(W) > int64(len(payload))*8 {
		avail := len(payload) * 8
		i := avail / W
		return nil, fmt.Errorf("grib1: section 4: reading coded value %d of %d: octetio: BitReader.ReadU: need %d bits, only %d remain",
			i, n, W, avail-i*W)
	}

	binScale := math.Pow(2, float64(d.BinaryScale))
	decScale := math.Pow(10, float64(-decimalScale))
	ref := d.Reference
	var win uint64
	nbits, pos := 0, 0
	mask := uint64(1)<<uint(W) - 1

	for base := 0; base < n; base += bdsCancelChunk {
		if err := gctx.Err(); err != nil {
			return nil, fmt.Errorf("grib1: section 4: %w", err)
		}
		end := base + bdsCancelChunk
		if end > n {
			end = n
		}
		switch W {
		case 8:
			for i := base; i < end; i++ {
				out[i] = T((ref + float64(payload[i])*binScale) * decScale)
			}
		case 16:
			j := base * 2
			for i := base; i < end; i++ {
				x := uint32(payload[j])<<8 | uint32(payload[j+1])
				j += 2
				out[i] = T((ref + float64(x)*binScale) * decScale)
			}
		case 32:
			j := base * 4
			for i := base; i < end; i++ {
				x := uint32(payload[j])<<24 | uint32(payload[j+1])<<16 | uint32(payload[j+2])<<8 | uint32(payload[j+3])
				j += 4
				out[i] = T((ref + float64(x)*binScale) * decScale)
			}
		default:
			for i := base; i < end; i++ {
				for nbits < W && pos < len(payload) {
					win = win<<8 | uint64(payload[pos])
					pos++
					nbits += 8
				}
				x := uint32((win >> uint(nbits-W)) & mask)
				nbits -= W
				out[i] = T((ref + float64(x)*binScale) * decScale)
			}
		}
	}
	return out, nil
}
