package shared_test

import (
	"errors"
	"math"
	"regexp"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/pricing/internal/domain/shared"
)

var (
	propIDPattern       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}\z`)
	propCurrencyPattern = regexp.MustCompile(`^[A-Z]{3}\z`)
)

// propAnyString mixes unconstrained strings with strings drawn from the id alphabet, so both the accepting and the
// rejecting side of the validators are exercised.
func propAnyString() *rapid.Generator[string] {
	return rapid.OneOf(
		rapid.String(),
		rapid.StringMatching(`[A-Za-z0-9._:-]{0,70}`),
		rapid.StringMatching(`[A-Z]{0,4}`),
	)
}

// TestValidIDMatchesItsDocumentedGrammarProp: ValidID accepts exactly 1..64 characters of A-Za-z0-9._:- starting with a
// letter or digit.
func TestValidIDMatchesItsDocumentedGrammarProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := propAnyString().Draw(t, "s")
		if got, want := shared.ValidID(s), propIDPattern.MatchString(s); got != want {
			t.Fatalf("ValidID(%q) = %v, want %v", s, got, want)
		}
	})
}

// TestValidCurrencyMatchesItsDocumentedGrammarProp: exactly three upper-case ASCII letters.
func TestValidCurrencyMatchesItsDocumentedGrammarProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := propAnyString().Draw(t, "s")
		if got, want := shared.ValidCurrency(s), propCurrencyPattern.MatchString(s); got != want {
			t.Fatalf("ValidCurrency(%q) = %v, want %v", s, got, want)
		}
	})
}

// TestMoneyCheckClassifiesEveryAmountProp: Check names a negative amount first, then a foreign currency, then an amount
// above MaxMinor, and accepts exactly 0..MaxMinor in the configured currency (no int64 edge slips through).
func TestMoneyCheckClassifiesEveryAmountProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		amount := rapid.OneOf(
			rapid.Int64(),
			rapid.Int64Range(-2, shared.MaxMinor+2),
			rapid.SampledFrom([]int64{math.MinInt64, -1, 0, shared.MaxMinor - 1, shared.MaxMinor, shared.MaxMinor + 1, math.MaxInt64}),
		).Draw(t, "amount")
		cur := rapid.SampledFrom([]string{"BRL", "BRL", "USD", "", "brl"}).Draw(t, "currency")
		err := shared.Money{AmountMinor: amount, Currency: cur}.Check("BRL")
		switch {
		case amount < 0:
			if !errors.Is(err, shared.ErrNegativeAmount) {
				t.Fatalf("%d %s: err = %v, want ErrNegativeAmount", amount, cur, err)
			}
		case cur != "BRL":
			if !errors.Is(err, shared.ErrCurrencyMismatch) {
				t.Fatalf("%d %s: err = %v, want ErrCurrencyMismatch", amount, cur, err)
			}
		case amount > shared.MaxMinor:
			if !errors.Is(err, shared.ErrValidation) {
				t.Fatalf("%d %s: err = %v, want ErrValidation", amount, cur, err)
			}
		default:
			if err != nil {
				t.Fatalf("%d %s: err = %v, want nil", amount, cur, err)
			}
		}
	})
}

// TestUTCNormalisesToTheStoredInstantProp: UTC is idempotent, lands in UTC at microsecond precision, never moves the
// instant forward or by a microsecond or more, and keeps the zero time zero.
func TestUTCNormalisesToTheStoredInstantProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		sec := rapid.Int64Range(-62135596800, 253402300799).Draw(t, "sec")
		nsec := rapid.Int64Range(0, 999999999).Draw(t, "nsec")
		zone := time.FixedZone("z", rapid.IntRange(-12*3600, 14*3600).Draw(t, "offset"))
		in := time.Unix(sec, nsec).In(zone)
		got := shared.UTC(in)
		if in.IsZero() {
			if !got.IsZero() {
				t.Fatalf("UTC(zero) = %v", got)
			}
			return
		}
		if got.Location() != time.UTC || got.Nanosecond()%1000 != 0 {
			t.Fatalf("UTC(%v) = %v: not UTC at microsecond precision", in, got)
		}
		if !shared.UTC(got).Equal(got) {
			t.Fatalf("UTC is not idempotent for %v", in)
		}
		if got.After(in) || in.Sub(got) >= time.Microsecond {
			t.Fatalf("UTC(%v) = %v moved the instant by %v", in, got, in.Sub(got))
		}
	})
}

// TestTierValidIsExactlyTheFiveNamesProp: Valid holds for the five documented tiers only, and Tiers lists the four
// classic ones (never CONSOLIDATED) without duplicates.
func TestTierValidIsExactlyTheFiveNamesProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := rapid.OneOf(rapid.String(), rapid.SampledFrom([]string{"SAME_DAY", "NEXT_DAY", "TWO_DAY", "STANDARD", "CONSOLIDATED", "standard", "STANDARD "})).Draw(t, "tier")
		want := s == "SAME_DAY" || s == "NEXT_DAY" || s == "TWO_DAY" || s == "STANDARD" || s == "CONSOLIDATED"
		if got := shared.Tier(s).Valid(); got != want {
			t.Fatalf("Tier(%q).Valid() = %v, want %v", s, got, want)
		}
	})
	seen := map[shared.Tier]bool{}
	for _, tier := range shared.Tiers() {
		if !tier.Valid() || tier == shared.TierConsolidated || seen[tier] {
			t.Fatalf("Tiers() holds %q (valid=%v, duplicate=%v)", tier, tier.Valid(), seen[tier])
		}
		seen[tier] = true
	}
	if len(seen) != 4 {
		t.Fatalf("Tiers() holds %d tiers, want 4", len(seen))
	}
}
