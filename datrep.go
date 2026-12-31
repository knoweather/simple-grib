package grib

import (
	"context"
	"errors"
	"fmt"

	"github.com/knoweather/simple-grib/grid"
	"github.com/knoweather/simple-grib/internal/octetio"
	"github.com/knoweather/simple-grib/pack"
	"github.com/knoweather/simple-grib/spec"
)

// DataRep is the parsed section 5: the expected value count and the data
// representation template number, plus (for WMO-defined templates) a Walk
// over the template fields. Fields is nil for local/unknown templates; in
// that case Values() fails in the pack layer with a clear error.
type DataRep struct {
	TemplateNumber int // octets 10-11
	NumValues      int // octets 6-9: expected output length after the bitmap
	Fields         *spec.Walk
}

// DataRep parses section 5 (missing → *ErrSectionAbsent). A section too short
// to carry its fixed header (numberOfValues at octets 6-9, the template
// number at octets 10-11) is rejected here instead of silently yielding zero
// values (bug.md §2.4).
func (m *Message) DataRep() (*DataRep, error) {
	if m.g1 != nil {
		return dataRepFromGRIB1(m.g1), nil
	}
	sec, err := m.Section(5)
	if err != nil {
		return nil, err
	}
	r := octetio.New(sec.Data)
	nv, err := r.U32(5) // octets 6-9
	if err != nil {
		return nil, fmt.Errorf("grib: section 5 too short for numberOfValues (octets 6-9): %w", err)
	}
	tmplNo, err := r.U16(9) // octets 10-11
	if err != nil {
		return nil, fmt.Errorf("grib: section 5 too short for the data representation template number (octets 10-11): %w", err)
	}

	dr := &DataRep{TemplateNumber: int(tmplNo), NumValues: int(nv)}
	if def, ok := spec.Template(5, int(tmplNo)); ok {
		w, err := spec.NewWalk(def, sec.Data)
		if err != nil {
			return nil, err
		}
		dr.Fields = w
	}
	return dr, nil
}

// ErrUnsupportedBitmap reports a section 6 bitmap indicator the reader cannot
// handle: indicators 1-253 (a bitmap predetermined by the centre, not present
// in the section) and 254 (bitmap defined earlier in the same message). Only
// indicator 0 (bitmap right here) and 255 (no bitmap) are supported.
type ErrUnsupportedBitmap struct{ Indicator int }

func (e *ErrUnsupportedBitmap) Error() string {
	return fmt.Sprintf("grib: section 6: unsupported bitmap indicator %d (only 0 = bitmap in this section and 255 = no bitmap are supported)", e.Indicator)
}

// Values decodes all data values of the message in scan order. It ties
// together the grid point count, the section 5 value count, an optional
// section 6 bitmap, and the pack registry:
//
//   - the grid point count comes from the section 3 definition;
//   - with a bitmap (indicator 0), its popcount over the first GridPoints
//     bits must equal NumValues, otherwise it is an error;
//   - without a bitmap (no section 6, or indicator 255), NumValues must equal
//     the grid point count, otherwise it is an error;
//   - the section 7 payload (from octet 6) is handed to pack.Unpack.
//
// Messages that carry the local-use WebP image template (5.49152) have no
// numeric values: Values returns *pack.ErrNotNumeric — use WebP, WebPInfo or
// WebPImage instead.
func (m *Message) Values() ([]float32, error) {
	return m.ValuesContext(context.Background())
}

// ValuesContext is Values with cooperative cancellation. ctx == nil is treated
// as context.Background(). Cancellation is checked between parsing steps and at
// block/chunk boundaries inside pack decoders (not per value); a single
// compressed payload block (e.g. one JPEG 2000 tier-1 code block or one stdlib
// PNG decode call) is not interrupted mid-call. On cancellation it returns no
// partial slice and an error wrapping ctx.Err() for errors.Is.
//
// Decoding runs on the calling goroutine and spawns no background workers, so a
// canceled call leaves no goroutines behind. Custom pack.Unpacker implementations
// registered via pack.Register only honor cancellation if they read
// pack.Context.Context themselves.
func (m *Message) ValuesContext(ctx context.Context) ([]float32, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("grib: decoding canceled: %w", err)
	}
	if m.g1 != nil {
		return m.g1.ValuesContext(ctx)
	}
	pctx, err := m.valuesContext(ctx)
	if err != nil {
		return nil, err
	}
	vals, err := pack.Unpack(pctx)
	if err != nil {
		return nil, m.unpackErr(err)
	}
	return vals, nil
}

// valuesContext validates the per-message metadata and builds the pack context
// shared by ValuesContext and Values64Context.
func (m *Message) valuesContext(ctx context.Context) (*pack.Context, error) {
	if err := m.valuesMeta(); err != nil {
		return nil, err
	}
	if m.valTemplateIsWebP() {
		return nil, &pack.ErrNotNumeric{Template: m.valDR.TemplateNumber, Format: "WebP image"}
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("grib: decoding canceled: %w", err)
	}
	return &pack.Context{
		TemplateNumber: m.valDR.TemplateNumber,
		Fields:         m.valDR.Fields,
		Data:           m.valSec7,
		NumValues:      m.valNumVals,
		Bitmap:         m.valBitmap,
		GridPoints:     m.valGrid,
		Context:        ctx,
	}, nil
}

// unpackErr maps a pack error to the Message API contract: cancellation is
// re-wrapped so errors.Is keeps working, and an unknown template without spec
// fields is reported as ErrUnknownTemplate.
func (m *Message) unpackErr(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("grib: %w", err)
	}
	if m.valDR.Fields == nil {
		return &ErrUnknownTemplate{Section: 5, Number: m.valDR.TemplateNumber}
	}
	return err
}

func (m *Message) valTemplateIsWebP() bool {
	return m.valDR != nil && m.valDR.TemplateNumber == pack.TemplateWebP
}

func (m *Message) valuesMeta() error {
	m.valOnce.Do(func() {
		g, err := m.Grid()
		if err != nil {
			m.valMetaErr = err
			return
		}
		dr, err := m.DataRep()
		if err != nil {
			m.valMetaErr = err
			return
		}
		m.valGrid = g.NumPoints()
		m.valNumVals = dr.NumValues
		m.valDR = dr
		if dr.TemplateNumber == pack.TemplateWebP {
			// 5.49152 是图像载荷，先报 ErrNotNumeric，不跑数值点数校验。
			return
		}

		if declared := g.NumPointsDeclared(); declared > 0 && declared != m.valGrid {
			m.valMetaErr = fmt.Errorf("grib: section 3 declares %d data points but the grid definition computes %d",
				declared, m.valGrid)
			return
		}

		var bitmap *octetio.Bits
		if sec6, ok := m.byNum[6]; ok {
			ind, err := octetio.New(sec6.Data).U8(5)
			if err != nil {
				m.valMetaErr = fmt.Errorf("grib: section 6 too short for the bitmap indicator: %w", err)
				return
			}
			switch {
			case ind == 0:
				bitmap = octetio.NewBits(sec6.Data[6:])
				if got := bitmap.Popcount(m.valGrid); got != m.valNumVals {
					m.valMetaErr = fmt.Errorf("grib: section 6: bitmap popcount over %d grid points is %d, want numberOfValues %d",
						m.valGrid, got, m.valNumVals)
					return
				}
			case ind == 255:
			default:
				m.valMetaErr = &ErrUnsupportedBitmap{Indicator: int(ind)}
				return
			}
		}
		if bitmap == nil && m.valNumVals != m.valGrid {
			m.valMetaErr = fmt.Errorf("grib: numberOfValues %d != grid point count %d (no bitmap to reconcile)",
				m.valNumVals, m.valGrid)
			return
		}
		sec7, err := m.Section(7)
		if err != nil {
			m.valMetaErr = err
			return
		}
		m.valBitmap = bitmap
		m.valSec7 = sec7.Data[5:]
	})
	return m.valMetaErr
}

// Grid parses the section 3 grid definition (delegated to the grid package).
func (m *Message) Grid() (*grid.Definition, error) {
	if m.g1 != nil {
		return m.g1.Grid()
	}
	sec, err := m.Section(3)
	if err != nil {
		return nil, err
	}
	return grid.New(sec.Data)
}

// Values64 returns the data values at float64 precision.
//
// For GRIB1 this is native precision: the reference value is an IBM float
// (24-bit mantissa) and the formula (R + X·2^E)·10^(−D) is evaluated in
// float64 — a direct downcast to float32 would lose significant digits. For
// GRIB2 the values are IEEE binary32; widening them neither adds nor removes
// precision (use Values for native precision). Simple (5.0) and IEEE (5.4)
// GRIB2 fields decode straight into the float64 slice, the rest are widened
// from their float32 result.
func (m *Message) Values64() ([]float64, error) {
	return m.Values64Context(context.Background())
}

// Values64Context is Values64 with the same cooperative cancellation contract
// as ValuesContext: nil ctx means context.Background(), canceled calls return
// (nil, error wrapping ctx.Err()) with no partial slice.
func (m *Message) Values64Context(ctx context.Context) ([]float64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("grib: decoding canceled: %w", err)
	}
	if m.g1 != nil {
		return m.g1.Values64Context(ctx)
	}
	pctx, err := m.valuesContext(ctx)
	if err != nil {
		return nil, err
	}
	vals, err := pack.Unpack64(pctx)
	if err != nil {
		return nil, m.unpackErr(err)
	}
	return vals, nil
}
