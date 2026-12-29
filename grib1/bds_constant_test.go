package grib1

import "testing"

func bdsConstantRaw(payloadLen, unused int) []byte {
	n := 11 + payloadLen
	b := make([]byte, n)
	putU24(b[0:], n)
	b[3] = byte(unused)
	putSmag16(b[4:], 0)
	copy(b[6:10], ibmOf(273.15))
	b[10] = 0 // bitsPerValue = 0
	return b
}

func TestConstantFieldBDSPayloadCheck(t *testing.T) {
	gds := gdsLatLon(3, 2, 10, 20, 5, 25, 5, 5, 0)
	cases := []struct {
		name    string
		payload int
		unused  int
		wantOK  bool
	}{
		{"bare 11-byte header, no payload", 0, 0, true},
		{"even-length pad byte, 8 unused", 1, 8, true},
		{"even-length pad byte, 0 unused declared", 1, 0, true},
		{"two payload bytes, 15 unused declared", 2, 15, false},
		{"large non-empty payload", 100, 8, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg := buildMessage(t, pdsOpts{param: 11, levelType: 100, level: 500, flags: pdsFlagGDS},
				gds, nil, bdsConstantRaw(tc.payload, tc.unused))
			m, err := Parse(0, 0, msg)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			vals, err := m.Values64()
			if tc.wantOK {
				if err != nil {
					t.Fatalf("Values64: %v", err)
				}
				if len(vals) != 6 {
					t.Fatalf("len(values) = %d, want 6", len(vals))
				}
				if _, cerr := m.CodedValues(); cerr != nil {
					t.Fatalf("CodedValues: %v", cerr)
				}
			} else {
				if err == nil {
					t.Fatal("Values64 succeeded for inconsistent constant-field payload")
				}
				if _, cerr := m.CodedValues(); cerr == nil {
					t.Fatal("CodedValues succeeded for inconsistent constant-field payload")
				}
			}
		})
	}
}
