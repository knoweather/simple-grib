package gribw

import "testing"

func TestZeroShortcutDNonZero(t *testing.T) {
	// v == R with D != 0: raw = 0 decodes to R*10^-D, not R. v=27315 cannot be
	// represented in 10/8 bits, so both encoders must fail instead of emitting raw=0.
	badVals := make([]float32, 9)
	for i := range badVals {
		badVals[i] = 27315
	}
	if _, _, err := EncodeSimple(badVals, SimpleParams{R: 27315, E: 0, D: 2, Bits: 10}); err == nil {
		t.Fatal("EncodeSimple accepted v==R shortcut for D=2")
	}
	if _, _, err := EncodePNG(badVals, SimpleParams{R: 27315, E: 0, D: 2, Bits: 8}); err == nil {
		t.Fatal("EncodePNG accepted v==R shortcut for D=2")
	}

	// R=10, E=0, D=1: v=10 (equal to R) needs raw=(10*10-10)=90; v=1 (the decoded
	// raw=0 value) needs raw=0. Both must round-trip bit-exact.
	inR := make([]float32, 9)
	inZero := make([]float32, 9)
	for i := range inR {
		inR[i] = 10
		inZero[i] = 1
	}
	p := SimpleParams{R: 10, E: 0, D: 1, Bits: 8}
	sec5, payload, err := EncodeSimple(inR, p)
	if err != nil {
		t.Fatalf("EncodeSimple v==R: %v", err)
	}
	p6bRoundTrip(t, "simple v==R D=1", inR, sec5, payload)

	sec5z, payloadz, err := EncodeSimple(inZero, p)
	if err != nil {
		t.Fatalf("EncodeSimple v==decodedZero: %v", err)
	}
	for i, b := range payloadz {
		if b != 0 {
			t.Fatalf("raw=0 shortcut payload[%d] = %d, want 0", i, b)
		}
	}
	p6bRoundTrip(t, "simple v==decodedZero", inZero, sec5z, payloadz)

	pp := SimpleParams{R: 10, E: 0, D: 1, Bits: 8}
	psec5, ppl, err := EncodePNG(inR, pp)
	if err != nil {
		t.Fatalf("EncodePNG v==R: %v", err)
	}
	p6bRoundTrip(t, "PNG v==R D=1", inR, psec5, ppl)
}

func TestZeroShortcutExtremeScales(t *testing.T) {
	zeros := make([]float32, 9)

	// Degenerate decoder scale factors: raw=0 decodes to NaN, so finite inputs
	// other than a representable zero value must fail loudly rather than emit NaN.
	for _, p := range []SimpleParams{
		{R: 0, E: 32767, D: 0, Bits: 8},
		{R: 0, E: 0, D: -32767, Bits: 8},
	} {
		if _, _, err := EncodeSimple(zeros, p); err == nil {
			t.Fatalf("EncodeSimple succeeded for degenerate scales %+v", p)
		}
		pp := p
		pp.Bits = 8
		if _, _, err := EncodePNG(zeros, pp); err == nil {
			t.Fatalf("EncodePNG succeeded for degenerate scales %+v", pp)
		}
	}

	// D=400 makes tenD = 10^400 overflow, but the decoder's 10^-D stays finite
	// and raw=0 still decodes to float32(27315*10^-400) = 0. v=0 matches that
	// decoded value, so the raw=0 shortcut is exact and must succeed.
	sec5, payload, err := EncodeSimple(zeros, SimpleParams{R: 27315, E: 0, D: 400, Bits: 8})
	if err != nil {
		t.Fatalf("EncodeSimple raw=0 shortcut with D=400: %v", err)
	}
	p6bRoundTrip(t, "raw=0 shortcut with D=400", zeros, sec5, payload)
}
