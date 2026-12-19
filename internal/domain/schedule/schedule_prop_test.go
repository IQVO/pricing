package schedule_test

import (
	"errors"
	"reflect"
	"testing"

	"pgregory.net/rapid"

	"github.com/IQVO/pricing/internal/domain/schedule"
	"github.com/IQVO/pricing/internal/domain/shared"
)

func propAmount() *rapid.Generator[int64] {
	return rapid.OneOf(rapid.Int64Range(0, 5000), rapid.SampledFrom([]int64{0, 1, shared.MaxMinor - 1, shared.MaxMinor}))
}

// propTiers draws a complete schedule: the four classic tiers with a charge and an optional free-over threshold, and
// sometimes CONSOLIDATED too.
func propTiers(t *rapid.T) []schedule.TierCharge {
	var out []schedule.TierCharge
	for _, tier := range shared.Tiers() {
		tc := schedule.TierCharge{Tier: tier, Charge: brl(propAmount().Draw(t, "charge"))}
		if rapid.Bool().Draw(t, "hasFreeOver") {
			tc.FreeOver = brl(propAmount().Draw(t, "freeOver"))
		}
		out = append(out, tc)
	}
	if rapid.Bool().Draw(t, "consolidated") {
		out = append(out, schedule.TierCharge{Tier: shared.TierConsolidated, Charge: brl(propAmount().Draw(t, "cCharge"))})
	}
	return out
}

func propRequireAmount(t *rapid.T, c shared.Money) {
	if c.Currency != cur || c.AmountMinor < 0 {
		t.Fatalf("charge %+v is not a non-negative %s amount", c, cur)
	}
}

func propDeclared(tiers []schedule.TierCharge, tier shared.Tier) *schedule.TierCharge {
	for i := range tiers {
		if tiers[i].Tier == tier {
			return &tiers[i]
		}
	}
	return nil
}

// propWantCharge is the oracle: the tier's charge, zero past a declared free-over threshold or for an undeclared
// CONSOLIDATED.
func propWantCharge(declared *schedule.TierCharge, goods int64) int64 {
	if declared != nil && (declared.FreeOver.IsZero() || goods < declared.FreeOver.AmountMinor) {
		return declared.Charge.AmountMinor
	}
	return 0
}

// TestChargeForIsTheTierChargeOrFreeOverThresholdProp: for every tier and goods amount the charge is the tier's charge,
// or zero once the goods reach a declared free-over threshold; it is always in the schedule currency, never
// negative, and never grows when the goods grow (more goods can only make delivery cheaper). CONSOLIDATED without a
// declared charge is free, an unknown tier is refused.
func TestChargeForIsTheTierChargeOrFreeOverThresholdProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tiers := propTiers(t)
		s, _, err := schedule.Publish("sch-1", 1, tiers, 0, cur, t0)
		if err != nil {
			t.Fatal(err)
		}
		tier := rapid.SampledFrom(append(shared.Tiers(), shared.TierConsolidated, "BOGUS", "")).Draw(t, "tier")
		lo := propAmount().Draw(t, "goodsLow")
		hi := lo + propAmount().Draw(t, "extra")
		cLo, errLo := s.ChargeFor(tier, brl(lo))
		cHi, errHi := s.ChargeFor(tier, brl(hi))
		declared := propDeclared(tiers, tier)
		if declared == nil && tier != shared.TierConsolidated {
			if !errors.Is(errLo, shared.ErrValidation) || !errors.Is(errHi, shared.ErrValidation) {
				t.Fatalf("tier %q: errs = %v, %v, want ErrValidation", tier, errLo, errHi)
			}
			return
		}
		if errLo != nil || errHi != nil {
			t.Fatalf("tier %q: errs = %v, %v", tier, errLo, errHi)
		}
		propRequireAmount(t, cLo)
		propRequireAmount(t, cHi)
		if cHi.AmountMinor > cLo.AmountMinor {
			t.Fatalf("tier %q: charge grew from %d (goods %d) to %d (goods %d)", tier, cLo.AmountMinor, lo, cHi.AmountMinor, hi)
		}
		if want := propWantCharge(declared, lo); cLo.AmountMinor != want {
			t.Fatalf("tier %q goods %d: charge %d, want %d (declared %+v)", tier, lo, cLo.AmountMinor, want, declared)
		}
	})
}

// TestPublishRefusesAnIncompleteScheduleProp: dropping a classic tier is ErrIncompleteChargeSchedule.
func TestPublishRefusesAnIncompleteScheduleProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tiers := propTiers(t)
		drop := rapid.IntRange(0, 3).Draw(t, "drop")
		tiers = append(tiers[:drop:drop], tiers[drop+1:]...)
		if _, _, err := schedule.Publish("sch-1", 1, tiers, 0, cur, t0); !errors.Is(err, schedule.ErrIncompleteChargeSchedule) {
			t.Fatalf("dropped tier %d: err = %v", drop, err)
		}
	})
}

// TestPublishRefusesADuplicateTierProp: naming a tier twice is a validation error.
func TestPublishRefusesADuplicateTierProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tiers := propTiers(t)
		tiers = append(tiers, tiers[rapid.IntRange(0, len(tiers)-1).Draw(t, "dup")])
		if _, _, err := schedule.Publish("sch-1", 1, tiers, 0, cur, t0); !errors.Is(err, shared.ErrValidation) {
			t.Fatalf("duplicate tier: err = %v", err)
		}
	})
}

// TestPublishedScheduleKeepsSpeedOrderAndRoundTripsProp: the four classic tiers come out in speed order and the
// schedule survives Snapshot/Restore unchanged.
func TestPublishedScheduleKeepsSpeedOrderAndRoundTripsProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s, _, err := schedule.Publish("sch-1", 1, propTiers(t), 0, cur, t0)
		if err != nil {
			t.Fatal(err)
		}
		for i, tier := range shared.Tiers() {
			if got := s.Tiers()[i].Tier; got != tier {
				t.Fatalf("tier %d = %s, want %s", i, got, tier)
			}
		}
		back, err := schedule.Restore(s.Snapshot())
		if err != nil || !reflect.DeepEqual(back.Snapshot(), s.Snapshot()) {
			t.Fatalf("Snapshot/Restore round trip: %v", err)
		}
	})
}
