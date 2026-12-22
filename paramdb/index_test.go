package paramdb

import "testing"

// linearTiersLookup is the original full-table tiers lookup, used as the oracle
// for the bucketed index.
func linearTiersLookup(t tiers, q Map) (string, bool) {
	for ti := range t {
		c := &t[ti]
		best := ""
		bestCnt := -1
		found := false
		for i := range c.entries {
			if cnt, ok := c.entries[i].matchCount(q); ok {
				if cnt >= bestCnt {
					best, bestCnt, found = c.entries[i].result, cnt, true
				}
			}
		}
		if found {
			return best, true
		}
	}
	return "", false
}

func conceptSets() []struct {
	name string
	t    tiers
} {
	return []struct {
		name string
		t    tiers
	}{
		{"shortNameG2", shortNameG2},
		{"nameG2", nameG2},
		{"paramIdG2", paramIdG2},
		{"unitsG2", unitsG2},
		{"shortNameG1", shortNameG1},
		{"nameG1", nameG1},
		{"paramIdG1", paramIdG1},
		{"unitsG1", unitsG1},
		{"typeOfLevelG2", typeOfLevelG2},
		{"typeOfLevelG1", typeOfLevelG1},
		{"mtg2Via", mtg2ViaConcept},
		{"mtg2Switch", mtg2SwitchConcept},
	}
}

// queryFromEntry builds a query Map satisfying one entry exactly. When pad is
// true, integer values are rewritten with a redundant leading zero to exercise
// the integer-normalized bucket keys.
func queryFromEntry(e *entry, pad bool) Map {
	q := make(Map, len(e.conds))
	for _, kv := range e.conds {
		v := kv.val
		if pad && isAllDigits(v) && v != "" {
			v = "0" + v
		}
		q[kv.key] = v
	}
	return q
}

func isAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func TestIndexMatchesLinearScan(t *testing.T) {
	for _, set := range conceptSets() {
		t.Run(set.name, func(t *testing.T) {
			for ti := range set.t {
				c := &set.t[ti]
				if c.key != "" {
					// Every entry must be reachable through exactly one bucket or rest slot.
					seen := make([]bool, len(c.entries))
					for _, idxs := range c.buckets {
						for _, idx := range idxs {
							if idx < 0 || idx >= len(seen) || seen[idx] {
								t.Fatalf("tier %d: bucket entry %d invalid or duplicated", ti, idx)
							}
							seen[idx] = true
						}
					}
					for _, idx := range c.rest {
						if idx < 0 || idx >= len(seen) || seen[idx] {
							t.Fatalf("tier %d: rest entry %d invalid or duplicated", ti, idx)
						}
						seen[idx] = true
					}
					for i, ok := range seen {
						if !ok {
							t.Fatalf("tier %d: entry %d missing from index", ti, i)
						}
					}
				}

				// Sample entries across the tier (start, end, spread).
				n := len(c.entries)
				if n == 0 {
					continue
				}
				step := n / 8
				if step < 1 {
					step = 1
				}
				var probes []int
				for i := 0; i < n; i += step {
					probes = append(probes, i)
				}
				if probes[len(probes)-1] != n-1 {
					probes = append(probes, n-1)
				}
				for _, pi := range probes {
					e := &c.entries[pi]
					cases := []struct {
						label string
						q     Map
					}{
						{"exact", queryFromEntry(e, false)},
						{"zero-padded", queryFromEntry(e, true)},
					}
					// Query without the indexed key: only wildcard entries can match.
					if c.key != "" {
						noKey := queryFromEntry(e, false)
						delete(noKey, c.key)
						cases = append(cases, struct {
							label string
							q     Map
						}{"without-index-key", noKey})
						other := queryFromEntry(e, false)
						other[c.key] = "999999"
						cases = append(cases, struct {
							label string
							q     Map
						}{"unknown-index-key", other})
					}
					for _, tc := range cases {
						gotV, gotOK := c.lookup(tc.q)
						wantV, wantOK := linearTiersLookup(tiers{*c}, tc.q)
						if gotOK != wantOK || gotV != wantV {
							t.Fatalf("tier %d entry %d (%s): lookup = %q,%v; linear = %q,%v; query=%v",
								ti, pi, tc.label, gotV, gotOK, wantV, wantOK, tc.q)
						}
					}
				}
			}
		})
	}
}

func TestIndexValueMatchesValueEq(t *testing.T) {
	values := []string{"0", "00", "+0", "-0", "1", "01", "+1", "007", "-3", "1.0", "1e2", "abc", "", Missing}
	for _, a := range values {
		for _, b := range values {
			if valueEq(a, b) && indexValue(a) != indexValue(b) {
				t.Errorf("valueEq(%q,%q) true but indexValue = %q vs %q", a, b, indexValue(a), indexValue(b))
			}
		}
	}
}

// Verify leading-zero/trailing-space style differences cannot slip through the index.
func TestIndexLookupNumericalForms(t *testing.T) {
	q := Map{
		"parameterNumber":   "000",
		"discipline":        "0",
		"parameterCategory": "00",
		"mtg2":              "0",
		"centre":            "0078",
	}
	want, wantOK := linearTiersLookup(shortNameG2, q)
	got, gotOK := shortNameG2.lookup(q)
	if gotOK != wantOK || got != want {
		t.Fatalf("lookup = %q,%v; linear = %q,%v", got, gotOK, want, wantOK)
	}
}
