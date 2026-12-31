package pack

import "testing"

// TestJPCContextTablesMatchFormulas verifies the precomputed lookup tables
// produce exactly the context numbers and sign predictions of the formulas.
func TestJPCContextTablesMatchFormulas(t *testing.T) {
	for o := 0; o < 4; o++ {
		for f8 := 0; f8 < 256; f8++ {
			if got, want := zeroCodingContext(int32(f8), o), zeroCodingContextSlow(int32(f8), o); got != want {
				t.Fatalf("zeroCodingContext(%#x, %d) = %d, want %d", f8, o, got, want)
			}
		}
	}
	for k := 0; k < 256; k++ {
		f := int32(k << 4)
		wantCtx := func() int {
			hc, vc := signCounts(f)
			if hc < 0 {
				hc, vc = -hc, -vc
			}
			if hc == 0 {
				if vc == -1 {
					return jpcScCtxNo + 1
				} else if vc == 0 {
					return jpcScCtxNo
				}
				return jpcScCtxNo + 1
			}
			switch vc {
			case -1:
				return jpcScCtxNo + 2
			case 0:
				return jpcScCtxNo + 3
			default:
				return jpcScCtxNo + 4
			}
		}()
		hc, vc := signCounts(f)
		wantPred := false
		if !(hc == 0 && vc == 0) {
			wantPred = !(hc > 0 || (hc == 0 && vc > 0))
		}
		gotCtx, gotPred := signContextAndPrediction(f)
		if gotCtx != wantCtx || gotPred != wantPred {
			t.Fatalf("signContextAndPrediction(%#x) = (%d, %v), want (%d, %v)", f, gotCtx, gotPred, wantCtx, wantPred)
		}
	}
}
