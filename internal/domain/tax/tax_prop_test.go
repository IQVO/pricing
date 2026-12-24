package tax_test

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"pgregory.net/rapid"

	"github.com/IQVO/pricing/internal/domain/shared"
	"github.com/IQVO/pricing/internal/domain/tax"
)

// propPrefixes is a small alphabet, so random bands overlap, touch and nest often; the last entries are malformed.
var propPrefixes = []string{"000", "001", "005", "010", "09Z", "100", "10A", "ZZZ", "00", "abc", "0000", ""}

func propPrefix() *rapid.Generator[string] { return rapid.SampledFrom(propPrefixes) }

func propBand() *rapid.Generator[tax.TaxBand] {
	return rapid.Custom(func(t *rapid.T) tax.TaxBand {
		return tax.TaxBand{
			PostalPrefixFrom: propPrefix().Draw(t, "from"), PostalPrefixTo: propPrefix().Draw(t, "to"),
			RateBasisPoints: rapid.OneOf(rapid.IntRange(-1, 10001), rapid.SampledFrom([]int{0, 10000})).Draw(t, "rate"),
		}
	})
}

// propExpectedBandErrors lists the sentinel errors a band list must be refused with; empty means acceptable.
func propExpectedBandErrors(bands []tax.TaxBand) []error {
	if len(bands) == 0 || len(bands) > tax.MaxBands {
		return []error{shared.ErrValidation}
	}
	var want []error
	for _, b := range bands {
		if !tax.ValidPrefix(b.PostalPrefixFrom) || !tax.ValidPrefix(b.PostalPrefixTo) || b.PostalPrefixFrom > b.PostalPrefixTo {
			want = append(want, shared.ErrValidation)
		} else if b.RateBasisPoints < 0 || b.RateBasisPoints > tax.MaxRateBasisPoints {
			want = append(want, tax.ErrRateOutOfRange)
		}
	}
	if len(want) > 0 {
		return want
	}
	for i, a := range bands {
		for _, b := range bands[i+1:] {
			if a.PostalPrefixFrom <= b.PostalPrefixTo && b.PostalPrefixFrom <= a.PostalPrefixTo {
				return []error{tax.ErrOverlappingTaxBand}
			}
		}
	}
	return nil
}

func propRefusedFor(err error, want []error) bool {
	for _, w := range want {
		if errors.Is(err, w) {
			return true
		}
	}
	return false
}

// TestPublishAcceptsExactlyTheWellFormedDisjointBandsProp: a table is published iff every band is a valid ascending
// prefix pair with a rate in 0..10000 and no two bands share a prefix; the published bands are the input sorted,
// RateFor agrees with a linear scan for every prefix, and the table survives Snapshot/Restore unchanged.
func TestPublishAcceptsExactlyTheWellFormedDisjointBandsProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		bands := rapid.SliceOfN(propBand(), 0, 6).Draw(t, "bands")
		in := slices.Clone(bands)
		table, events, err := tax.Publish("tt-1", 1, bands, 0, t0)
		if !slices.Equal(in, bands) {
			t.Fatal("Publish modified its input")
		}
		if want := propExpectedBandErrors(bands); want != nil {
			if err == nil || !propRefusedFor(err, want) {
				t.Fatalf("bands %+v: err = %v, want one of %v", bands, err, want)
			}
			return
		}
		if err != nil || len(events) != 1 {
			t.Fatalf("bands %+v: events=%d err=%v", bands, len(events), err)
		}
		got := table.Bands()
		if len(got) != len(bands) || !slices.IsSortedFunc(got, func(a, b tax.TaxBand) int { return compareStr(a.PostalPrefixFrom, b.PostalPrefixFrom) }) {
			t.Fatalf("published bands %+v are not the sorted input %+v", got, bands)
		}
		propCheckRates(t, table, bands)
		back, err := tax.Restore(table.Snapshot())
		if err != nil || !reflect.DeepEqual(back.Snapshot(), table.Snapshot()) {
			t.Fatalf("Snapshot/Restore round trip: %v", err)
		}
	})
}

// propCheckRates compares RateFor with a linear scan of the (disjoint) input bands for every known prefix.
func propCheckRates(t *rapid.T, table *tax.TaxTable, bands []tax.TaxBand) {
	for _, p := range propPrefixes {
		want := 0
		for _, b := range bands {
			if p >= b.PostalPrefixFrom && p <= b.PostalPrefixTo {
				want = b.RateBasisPoints
			}
		}
		if r := table.RateFor(p); r != want || r < 0 || r > tax.MaxRateBasisPoints {
			t.Fatalf("RateFor(%q) = %d, want %d (bands %+v)", p, r, want, bands)
		}
	}
}

func compareStr(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// TestPublishVersionMustStrictlyIncreaseProp: for a valid table, version v over the current c is accepted iff
// 1 <= v <= MaxInt32 and v > c, and an out-of-range version is a validation error, a stale one non-increasing.
func TestPublishVersionMustStrictlyIncreaseProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		v := rapid.OneOf(rapid.Int64Range(-1, 5), rapid.SampledFrom([]int64{shared.MaxInt32, shared.MaxInt32 + 1})).Draw(t, "version")
		cur := rapid.Int64Range(0, 5).Draw(t, "current")
		_, _, err := tax.Publish("tt-1", v, []tax.TaxBand{{PostalPrefixFrom: "000", PostalPrefixTo: "999", RateBasisPoints: 100}}, cur, t0)
		switch {
		case v < 1 || v > shared.MaxInt32:
			if !errors.Is(err, shared.ErrValidation) {
				t.Fatalf("version %d: err = %v, want ErrValidation", v, err)
			}
		case v <= cur:
			if !errors.Is(err, tax.ErrNonIncreasingVersion) {
				t.Fatalf("version %d over %d: err = %v, want ErrNonIncreasingVersion", v, cur, err)
			}
		default:
			if err != nil {
				t.Fatalf("version %d over %d: %v", v, cur, err)
			}
		}
	})
}

// TestValidPrefixIsThreeUpperCaseLettersOrDigitsProp checks the prefix grammar on arbitrary strings.
func TestValidPrefixIsThreeUpperCaseLettersOrDigitsProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := rapid.OneOf(rapid.String(), rapid.StringMatching(`[0-9A-Za-z]{0,4}`)).Draw(t, "s")
		want := len(s) == 3
		for i := 0; want && i < len(s); i++ {
			c := s[i]
			want = c >= '0' && c <= '9' || c >= 'A' && c <= 'Z'
		}
		if got := tax.ValidPrefix(s); got != want {
			t.Fatalf("ValidPrefix(%q) = %v, want %v", s, got, want)
		}
	})
}
