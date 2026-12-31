package pack

import (
	"context"
	"fmt"
	"math"
)

// 数据表示模板号，用作注册表键（WMO 表 5.0 的模板号，即线上值）。
//
// Data-representation template numbers, used as registry keys (WMO table
// 5.0 / template numbers, on-wire values).
const (
	TemplateSimple   = 0     // 网格点数据 - 简单打包 / grid point data - simple packing
	TemplateIEEE     = 4     // 网格点数据 - IEEE 浮点 / grid point data - IEEE floating point
	TemplateJPEG2000 = 40    // JPEG 2000 码流 / JPEG 2000 code stream
	TemplatePNG      = 41    // 网格点数据 - PNG（灰度 1/2/4/8/16 bit）/ grid point data - PNG (grayscale 1/2/4/8/16-bit)
	TemplateWebP     = 49152 // 本地使用：WebP 图像载荷（自定义模板 5.49152）/ local use: WebP image payload (custom template 5.49152)
)

// ErrUnsupportedValue 报告模板字段值超出内置解码器支持范围。策略是
// fail-loud（响亮失败）：解码器绝不会替调用方猜测默认值。
//
// ErrUnsupportedValue reports a template field value outside the range the
// built-in decoders support. Policy is fail-loud: a decoder never guesses a
// default value on your behalf.
type ErrUnsupportedValue struct {
	// Template：数据表示模板号 / data-representation template number
	Template int
	// Field：字段名，例如 "type of original field values" / field name, e.g. "type of original field values"
	Field string
	// Value：越界的原始值 / the offending raw value
	Value int64
}

// Error 实现 error 接口，格式为 "pack: template %d: unsupported value for %s: %d"。
//
// Error implements the error interface with the message
// "pack: template %d: unsupported value for %s: %d".
func (e *ErrUnsupportedValue) Error() string {
	return fmt.Sprintf("pack: template %d: unsupported value for %s: %d", e.Template, e.Field, e.Value)
}

// SimplePacking 持有模板 5.0 的头部字段（第 5 段第 12-21 八位组）。E 与 D
// 以符号幅值形式存储（bit 15 = 符号，低 15 位 = 幅值），这是 GRIB2 生态约定——
// ecCodes 的 grib_set 把 D=-2 写成 0x8002，而非补码（WMO Note 56 就负值
// 引用 Regulation 92.1.5）。
//
// SimplePacking holds the template 5.0 header fields (section 5 octets
// 12-21). E and D are stored in sign-magnitude form (bit 15 = sign, low 15
// bits = magnitude), the GRIB2 ecosystem convention — eccodes grib_set
// writes D=-2 as 0x8002, not two's complement (WMO Note 56 cites Regulation
// 92.1.5 for negative values).
type SimplePacking struct {
	// R：参考值，IEEE 754 binary32，已按 10^D 预缩放 / reference value, IEEE 754 binary32, pre-scaled by 10^D
	R float32
	// E：二进制比例因子（符号幅值）/ binary scale factor (sign-magnitude)
	E int16
	// D：十进制比例因子（符号幅值）/ decimal scale factor (sign-magnitude)
	D int16
	// Bits：每值位数；第 7 段是 numValues×Bits 的位流（MSB 在前），不是固定每值 4 字节 / bits per value; section 7 is a numValues×Bits bitstream (MSB first), not fixed 4 bytes/value
	Bits uint8
	// OrigType：原始场值类型（表 5.1：0=浮点，1=整数）/ type of original field values (table 5.1: 0=float, 1=int)
	OrigType uint8
}

// simpleDecode 实现 GRIB2 模板 5.0（网格点数据 - 简单打包）。公式与位流布局
// 以 ecCodes 参考实现为基准校准（ecmwf/eccodes：DataSimplePacking::unpack
// 加 grib_bits_any_endian_simple.h 中的 grib_decode_array；与 ecCodes
// 2.49.0 编码消息的逐值二分比对见 xcheck_test.go）：
//
//	value = (raw × 2^E + R) × 10^(−D)，E/D 带符号
//	raw = 第 7 段接下来的 Bits 位，按 MSB 在前读为无符号整数
//
// 注意参考值 R 已按 10^D 预缩放（例如 D=2 时参考值 273.15 K 存为 27315.0）。
//
// 生效规则：
//   - 第 7 段数据长度必须等于 ceil(numValues×Bits/8) 字节（bits > 0），
//     或 0 字节（bits == 0，常数场）。输出恰好 numValues 项。（第 7 段只按
//     扫描顺序存放位图有效的点；位图的应用由调用方负责。）
//   - raw == 0xFFFFFFFF 按普通值解码：简单打包下 ecCodes 不设置全 1 的
//     NaN 哨兵。
//   - origType 不在 {0,1} 内即拒绝（表 5.1 目前只定义这两个值）；它不影响
//     上面的公式。
//
// 性能：曾几何时逐值读位流是解码 CPU 的大头（pprof：BitReader.ReadU 中
// 逐位循环约占解码时间 75%）。现在 Bits ∈ {8,16,32} 走字节对齐快路径，
// 其余位宽走 64 位滑动窗口解码器；公式保持参考实现的精确运算次序，
// 结果仍与比对基准逐位一致。
//
// simpleDecode implements GRIB2 template 5.0 (grid point data - simple
// packing). The formula and bitstream layout are calibrated against the
// eccodes reference implementation (ecmwf/eccodes: DataSimplePacking::unpack
// plus grib_decode_array in grib_bits_any_endian_simple.h; binary
// differential cross-checks against eccodes 2.49.0-encoded messages are in
// xcheck_test.go):
//
//	value = (raw × 2^E + R) × 10^(−D), with E/D signed
//	raw = the next Bits bits of section 7, read MSB first as an unsigned integer
//
// Note the reference value R is stored pre-scaled by 10^D (e.g. a reference
// of 273.15 K with D=2 is stored as 27315.0).
//
// Rules in force:
//   - The section 7 data length must equal ceil(numValues×Bits/8) bytes
//     (bits > 0), or 0 bytes (bits == 0, constant field). Output has exactly
//     numValues items. (Section 7 only holds bitmap-valid points in scan
//     order; bitmap placement is the caller's job.)
//   - raw == 0xFFFFFFFF decodes as an ordinary value: eccodes does not set an
//     all-ones NaN sentinel for simple packing.
//   - origType outside {0,1} is rejected (table 5.1 currently defines only
//     these two values); it does not affect the formula above.
//
// Performance: reading the bitstream per value used to dominate decode CPU
// (pprof: the per-bit loop in BitReader.ReadU was ~75% of decode time).
// Unpacking now takes a byte-aligned fast path for Bits ∈ {8,16,32} and a
// 64-bit sliding-window decoder otherwise; the formula keeps the exact
// operation order of the reference implementation, so results are still
// bit-for-bit identical with the cross-check baselines.
func simpleDecode(p SimplePacking, data []byte, numValues int) ([]float32, error) {
	return simpleDecodeContext(context.Background(), p, data, numValues)
}

// simpleDecodeContext is simpleDecode with cancellation checks at value-chunk
// boundaries (cancelChunk values).
func simpleDecodeContext(ctx context.Context, p SimplePacking, data []byte, numValues int) ([]float32, error) {
	return simpleDecodeTyped[float32](ctx, p, data, numValues)
}

// simpleDecode64Context decodes into float64 directly. Every value is rounded
// to float32 before widening, so the result is bit-identical to
// float64(v) for each v of simpleDecodeContext while avoiding the float32
// intermediate slice and the second pass that would widen it.
func simpleDecode64Context(ctx context.Context, p SimplePacking, data []byte, numValues int) ([]float64, error) {
	return simpleDecodeTyped[float64](ctx, p, data, numValues)
}

// simpleDecodeTyped is the shared template 5.0 decoder for the float32 and
// float64 views. The byte-aligned widths (8/16/32) slice the payload and
// output per chunk and unroll the 16/32-bit loops so the compiler can drop
// the per-value bounds checks; other widths use the spanning sliding window.
func simpleDecodeTyped[T ~float32 | ~float64](ctx context.Context, p SimplePacking, data []byte, numValues int) ([]T, error) {
	ctx = nonNilContext(ctx)
	if err := contextErr(ctx); err != nil {
		return nil, err
	}
	want := (int(p.Bits)*numValues + 7) / 8
	if p.Bits == 0 {
		want = 0
	}
	if len(data) != want {
		return nil, fmt.Errorf("pack: template 5.0: data length %d != ceil(numValues×bits/8) = %d (numValues=%d, bits=%d)", len(data), want, numValues, p.Bits)
	}
	switch p.OrigType {
	case 0, 1:
	default:
		return nil, &ErrUnsupportedValue{Template: TemplateSimple, Field: "type of original field values", Value: int64(p.OrigType)}
	}
	if p.Bits > 32 {
		return nil, fmt.Errorf("pack: template 5.0: bitsPerValue %d out of range [0,32]", p.Bits)
	}

	twoE := math.Pow(2, float64(p.E))
	tenMinusD := math.Pow(10, -float64(p.D))
	fR := float64(p.R)
	eZero, dZero := p.E == 0, p.D == 0

	out := make([]T, numValues)
	if p.Bits == 0 {
		v := T(float32((0*twoE + fR) * tenMinusD))
		for base := 0; base < numValues; base += cancelChunk {
			if err := contextErr(ctx); err != nil {
				return nil, err
			}
			end := base + cancelChunk
			if end > numValues {
				end = numValues
			}
			o := out[base:end]
			for k := range o {
				o[k] = v
			}
		}
		return out, nil
	}

	W := int(p.Bits)
	// Sliding-window state for non-byte-aligned widths. At the start of each
	// iteration unread stream bits occupy win[0, nbits) (oldest at nbits-1);
	// nbits stays below W+8 <= 40, so refills never shift valid bits out.
	var win uint64
	nbits, pos := 0, 0
	mask := uint64(1)<<uint(W) - 1

	for base := 0; base < numValues; base += cancelChunk {
		if err := contextErr(ctx); err != nil {
			return nil, err
		}
		end := base + cancelChunk
		if end > numValues {
			end = numValues
		}
		o := out[base:end]
		switch W {
		case 8:
			d := data[base:end]
			for k := range o {
				o[k] = T(scaleSimple(uint32(d[k]), twoE, fR, tenMinusD, eZero, dZero))
			}
		case 16:
			d := data[2*base : 2*end]
			j, k := 0, 0
			for ; k+4 <= len(o); k += 4 {
				r0 := uint32(d[j])<<8 | uint32(d[j+1])
				r1 := uint32(d[j+2])<<8 | uint32(d[j+3])
				r2 := uint32(d[j+4])<<8 | uint32(d[j+5])
				r3 := uint32(d[j+6])<<8 | uint32(d[j+7])
				j += 8
				o[k] = T(scaleSimple(r0, twoE, fR, tenMinusD, eZero, dZero))
				o[k+1] = T(scaleSimple(r1, twoE, fR, tenMinusD, eZero, dZero))
				o[k+2] = T(scaleSimple(r2, twoE, fR, tenMinusD, eZero, dZero))
				o[k+3] = T(scaleSimple(r3, twoE, fR, tenMinusD, eZero, dZero))
			}
			for ; k < len(o); k++ {
				raw := uint32(d[j])<<8 | uint32(d[j+1])
				j += 2
				o[k] = T(scaleSimple(raw, twoE, fR, tenMinusD, eZero, dZero))
			}
		case 32:
			d := data[4*base : 4*end]
			j, k := 0, 0
			for ; k+2 <= len(o); k += 2 {
				r0 := uint32(d[j])<<24 | uint32(d[j+1])<<16 | uint32(d[j+2])<<8 | uint32(d[j+3])
				r1 := uint32(d[j+4])<<24 | uint32(d[j+5])<<16 | uint32(d[j+6])<<8 | uint32(d[j+7])
				j += 8
				o[k] = T(scaleSimple(r0, twoE, fR, tenMinusD, eZero, dZero))
				o[k+1] = T(scaleSimple(r1, twoE, fR, tenMinusD, eZero, dZero))
			}
			for ; k < len(o); k++ {
				raw := uint32(d[j])<<24 | uint32(d[j+1])<<16 | uint32(d[j+2])<<8 | uint32(d[j+3])
				j += 4
				o[k] = T(scaleSimple(raw, twoE, fR, tenMinusD, eZero, dZero))
			}
		default:
			for k := range o {
				for nbits < W && pos < len(data) {
					win = win<<8 | uint64(data[pos])
					pos++
					nbits += 8
				}
				raw := uint32((win >> uint(nbits-W)) & mask)
				nbits -= W
				o[k] = T(scaleSimple(raw, twoE, fR, tenMinusD, eZero, dZero))
			}
		}
	}
	return out, nil
}

// scaleSimple 按参考实现的精确运算次序套用模板 5.0 公式（与比对基准逐位
// 一致）：(raw×2^E + R) × 10^(−D)，全程 float64 计算，只在最后舍入到
// float32。eZero/dZero 标志跳过乘以恰好 1.0 的运算——这是 IEEE 恒等式，
// 两种走法按位相同。
//
// scaleSimple applies the template 5.0 formula in the reference
// implementation's exact operation order (bit-for-bit against the cross-check
// baselines): (raw×2^E + R) × 10^(−D), computed in float64 throughout and
// rounded to float32 only at the end. The eZero/dZero flags skip the
// multiplication by exactly 1.0 — an IEEE identity, bitwise identical either
// way.
func scaleSimple(raw uint32, twoE, fR, tenMinusD float64, eZero, dZero bool) float32 {
	switch {
	case eZero && dZero:
		return float32(float64(raw) + fR)
	case eZero:
		return float32((float64(raw) + fR) * tenMinusD)
	case dZero:
		return float32(float64(raw)*twoE + fR)
	default:
		return float32((float64(raw)*twoE + fR) * tenMinusD)
	}
}
