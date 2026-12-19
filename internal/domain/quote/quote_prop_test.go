package quote_test

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/pricing/internal/domain/quote"
	"github.com/IQVO/pricing/internal/domain/schedule"
	"github.com/IQVO/pricing/internal/domain/shared"
	"github.com/IQVO/pricing/internal/domain/tax"
)

// propScenario is a fully valid quote request plus the policies it is priced against.
type propScenario struct {
	in    quote.IssueInput
	sched *schedule.DeliveryChargeSchedule
	table *tax.TaxTable
	tiers map[shared.Tier]schedule.TierCharge
	rate  int
}

func propMoney() *rapid.Generator[int64] {
	return rapid.OneOf(rapid.Int64Range(0, 20000), rapid.SampledFrom([]int64{0, 1, shared.MaxMinor - 1, shared.MaxMinor}))
}

func propSchedule(t *rapid.T) (*schedule.DeliveryChargeSchedule, map[shared.Tier]schedule.TierCharge) {
	byTier := map[shared.Tier]schedule.TierCharge{}
	var tiers []schedule.TierCharge
	for _, tier := range append(shared.Tiers(), shared.TierConsolidated) {
		if tier == shared.TierConsolidated && rapid.Bool().Draw(t, "noConsolidated") {
			continue
		}
		tc := schedule.TierCharge{Tier: tier, Charge: brl(propMoney().Draw(t, "charge"))}
		if rapid.Bool().Draw(t, "hasFreeOver") {
			tc.FreeOver = brl(rapid.OneOf(propMoney(), rapid.Int64Range(0, 1000000)).Draw(t, "freeOver"))
		}
		tiers = append(tiers, tc)
		byTier[tier] = tc
	}
	s, _, err := schedule.Publish("sch-1", 1, tiers, 0, cur, t0)
	if err != nil {
		t.Fatal(err)
	}
	return s, byTier
}

// propDrawScenario draws 1..MaxLines distinct priced lines (quantities up to MaxQuantity, unit prices up to
// MaxMinor), a random partition of them into 1..MaxGroups groups, a schedule and one tax band.
func propDrawScenario(t *rapid.T) propScenario {
	n := rapid.IntRange(1, quote.MaxLines).Draw(t, "lines")
	if rapid.Bool().Draw(t, "few") {
		n = rapid.IntRange(1, 4).Draw(t, "fewLines")
	}
	in := quote.IssueInput{ID: "q-1", CartID: "cart-1", Currency: cur, TTL: time.Hour, Now: t0, DestinationPostalPrefix: "100"}
	unit := rapid.OneOf(propMoney(), rapid.Just(int64(shared.MaxMinor)))
	qty := rapid.OneOf(rapid.IntRange(1, 5), rapid.Just(quote.MaxQuantity))
	for i := 0; i < n; i++ {
		in.Lines = append(in.Lines, quote.LineInput{
			CatalogItemID: fmt.Sprintf("sku-%d", i), Quantity: qty.Draw(t, "qty"), Unit: brl(unit.Draw(t, "unit")),
			Priced: true, PriceVersion: int64(i + 1),
		})
	}
	nGroups := rapid.IntRange(1, min(n, quote.MaxGroups)).Draw(t, "groups")
	members := make([][]int, nGroups)
	for i := 0; i < n; i++ {
		g := rapid.IntRange(0, nGroups-1).Draw(t, "group")
		members[g] = append(members[g], i+1)
	}
	for g, nos := range members {
		if len(nos) > 0 {
			tier := rapid.SampledFrom(append(shared.Tiers(), shared.TierConsolidated)).Draw(t, "tier")
			in.Groups = append(in.Groups, quote.GroupInput{GroupNo: g + 1, OfferID: fmt.Sprintf("off-%d", g), Tier: tier, LineNos: nos})
		}
	}
	s, byTier := propSchedule(t)
	band := tax.TaxBand{PostalPrefixFrom: "000", PostalPrefixTo: "999", RateBasisPoints: rapid.OneOf(rapid.IntRange(0, 10000), rapid.SampledFrom([]int{0, 1, 5000, 9999, 10000})).Draw(t, "rate")}
	table, _, err := tax.Publish("tax-1", 1, []tax.TaxBand{band}, 0, t0)
	if err != nil {
		t.Fatal(err)
	}
	return propScenario{in: in, sched: s, table: table, tiers: byTier, rate: band.RateBasisPoints}
}

// propWant is the independent oracle: the arithmetic of ADR 0002 A10 in arbitrary precision.
func propWant(sc propScenario) (goods, delivery, taxMinor, total *big.Int) {
	goods, delivery = new(big.Int), new(big.Int)
	lineTotal := make([]*big.Int, len(sc.in.Lines))
	for i, l := range sc.in.Lines {
		lineTotal[i] = new(big.Int).Mul(big.NewInt(l.Unit.AmountMinor), big.NewInt(int64(l.Quantity)))
		goods.Add(goods, lineTotal[i])
	}
	for _, g := range sc.in.Groups {
		gg := new(big.Int)
		for _, no := range g.LineNos {
			gg.Add(gg, lineTotal[no-1])
		}
		tc, ok := sc.tiers[g.Tier]
		switch {
		case !ok:
		case !tc.FreeOver.IsZero() && gg.Cmp(big.NewInt(tc.FreeOver.AmountMinor)) >= 0:
		default:
			delivery.Add(delivery, big.NewInt(tc.Charge.AmountMinor))
		}
	}
	base := new(big.Int).Add(goods, delivery)
	taxMinor = new(big.Int).Mul(base, big.NewInt(int64(sc.rate)))
	taxMinor.Add(taxMinor, big.NewInt(5000))
	taxMinor.Div(taxMinor, big.NewInt(10000))
	return goods, delivery, taxMinor, base.Add(base, taxMinor)
}

// propDelivery sums the group charges of q, requiring each to be a non-negative amount in the quote currency.
func propDelivery(t *rapid.T, q *quote.PriceQuote) int64 {
	var sum int64
	for _, g := range q.Groups() {
		if g.DeliveryCharge.AmountMinor < 0 || g.DeliveryCharge.Currency != cur {
			t.Fatalf("group %d charge %+v", g.GroupNo, g.DeliveryCharge)
		}
		sum += g.DeliveryCharge.AmountMinor
	}
	return sum
}

// propGoods sums the line totals of q, requiring each to be unit price times quantity in cart order.
func propGoods(t *rapid.T, sc propScenario, q *quote.PriceQuote) int64 {
	var sum int64
	for i, l := range q.Lines() {
		if want := sc.in.Lines[i].Unit.AmountMinor * int64(sc.in.Lines[i].Quantity); l.LineTotal.AmountMinor != want || l.LineNo != i+1 {
			t.Fatalf("line %d total %+v, want %d", i+1, l, want)
		}
		sum += l.LineTotal.AmountMinor
	}
	return sum
}

// TestIssueArithmeticMatchesArbitraryPrecisionProp: for every valid request, up to the documented maxima (100 lines of
// 1000 units at 1e9 minor units, 50 groups charged 1e9, 100% tax) the quote's line totals, delivery charges, tax
// (half-up on goods plus delivery) and total equal the big-integer computation, so nothing overflows int64; tax is
// within 0..goods+delivery and the total never falls below the goods.
func TestIssueArithmeticMatchesArbitraryPrecisionProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		sc := propDrawScenario(t)
		q, events, err := quote.Issue(sc.in, sc.sched, sc.table)
		if err != nil || len(events) != 1 {
			t.Fatalf("Issue: events=%d err=%v", len(events), err)
		}
		goods, delivery, wantTax, wantTotal := propWant(sc)
		gotDelivery, gotGoods := propDelivery(t, q), propGoods(t, sc, q)
		if big.NewInt(gotGoods).Cmp(goods) != 0 || big.NewInt(gotDelivery).Cmp(delivery) != 0 {
			t.Fatalf("goods %d delivery %d, want %v and %v", gotGoods, gotDelivery, goods, delivery)
		}
		if big.NewInt(q.TaxMinor()).Cmp(wantTax) != 0 || big.NewInt(q.TotalMinor()).Cmp(wantTotal) != 0 {
			t.Fatalf("tax %d total %d, want %v and %v (rate %d)", q.TaxMinor(), q.TotalMinor(), wantTax, wantTotal, sc.rate)
		}
		if !wantTotal.IsInt64() || q.TaxMinor() < 0 || q.TaxMinor() > gotGoods+gotDelivery || q.TotalMinor() < gotGoods {
			t.Fatalf("tax %d total %d out of bounds for goods %d delivery %d", q.TaxMinor(), q.TotalMinor(), gotGoods, gotDelivery)
		}
		if q.TotalMinor() != gotGoods+gotDelivery+q.TaxMinor() {
			t.Fatalf("total %d != goods + delivery + tax", q.TotalMinor())
		}
	})
}

// TestIssueTaxIsMonotoneInTheRateProp: with everything else equal, a higher rate never lowers the tax or the total, and
// a zero rate quotes goods plus delivery exactly.
func TestIssueTaxIsMonotoneInTheRateProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		sc := propDrawScenario(t)
		r1 := rapid.IntRange(0, tax.MaxRateBasisPoints).Draw(t, "r1")
		r2 := rapid.IntRange(r1, tax.MaxRateBasisPoints).Draw(t, "r2")
		issue := func(rate int) *quote.PriceQuote {
			table, _, err := tax.Publish("tax-1", 1, []tax.TaxBand{{PostalPrefixFrom: "000", PostalPrefixTo: "999", RateBasisPoints: rate}}, 0, t0)
			if err != nil {
				t.Fatal(err)
			}
			q, _, err := quote.Issue(sc.in, sc.sched, table)
			if err != nil {
				t.Fatal(err)
			}
			return q
		}
		q0, q1, q2 := issue(0), issue(r1), issue(r2)
		if q0.TaxMinor() != 0 {
			t.Fatalf("zero rate taxed %d", q0.TaxMinor())
		}
		if q1.TaxMinor() > q2.TaxMinor() || q1.TotalMinor() > q2.TotalMinor() || q0.TotalMinor() > q1.TotalMinor() {
			t.Fatalf("rates %d <= %d: tax %d/%d total %d/%d", r1, r2, q1.TaxMinor(), q2.TaxMinor(), q1.TotalMinor(), q2.TotalMinor())
		}
	})
}

// TestIssueRefusesWhatTheCheckoutCouldNotFreezeProp: any single defect in an otherwise valid request is refused with
// the matching error and nothing is quoted.
func TestIssueRefusesWhatTheCheckoutCouldNotFreezeProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		sc := propDrawScenario(t)
		in := sc.in
		in.Lines = append([]quote.LineInput(nil), in.Lines...)
		i := rapid.IntRange(0, len(in.Lines)-1).Draw(t, "line")
		var want error
		switch rapid.IntRange(0, 5).Draw(t, "defect") {
		case 0:
			in.Lines[i].Priced, want = false, quote.ErrItemNotPriced
		case 1:
			in.Lines[i].Unit.AmountMinor, want = -1, shared.ErrNegativeAmount
		case 2:
			in.Lines[i].Unit.Currency, want = "USD", shared.ErrCurrencyMismatch
		case 3:
			in.Lines[i].Quantity, want = rapid.SampledFrom([]int{0, -1, quote.MaxQuantity + 1}).Draw(t, "badQty"), shared.ErrValidation
		case 4:
			in.Lines[i].Unit.AmountMinor, want = shared.MaxMinor+1, shared.ErrValidation
		default:
			in.Lines = nil
			want = quote.ErrEmptyQuote
		}
		q, events, err := quote.Issue(in, sc.sched, sc.table)
		if !errors.Is(err, want) || q != nil || len(events) != 0 {
			t.Fatalf("err = %v, quote = %v, events = %d, want %v", err, q, len(events), want)
		}
	})
}

// TestExpireIsLegalOnlyOnceTheQuoteLapsedProp: Expire before expiresAt is an illegal transition that changes nothing; at
// or after it the quote becomes EXPIRED at version 2, a second Expire is a no-op, and ExpiredAt is monotone in time.
func TestExpireIsLegalOnlyOnceTheQuoteLapsedProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		sc := propDrawScenario(t)
		q, _, err := quote.Issue(sc.in, sc.sched, sc.table)
		if err != nil {
			t.Fatal(err)
		}
		// anywhere in the first 90 minutes, and densely around the expiry instant itself
		at := t0.Add(time.Duration(rapid.OneOf(rapid.Int64Range(-5, 5400), rapid.Int64Range(3598, 3602)).Draw(t, "seconds")) * time.Second)
		lapsed := !at.Before(q.ExpiresAt())
		if q.ExpiredAt(at) != lapsed {
			t.Fatalf("ExpiredAt(%v) = %v with expiresAt %v", at, q.ExpiredAt(at), q.ExpiresAt())
		}
		err = q.Expire(at)
		if lapsed {
			if err != nil || q.State() != quote.StateExpired || q.Version() != 2 {
				t.Fatalf("lapsed Expire: err=%v state=%s version=%d", err, q.State(), q.Version())
			}
			if err := q.Expire(at.Add(time.Hour)); err != nil || q.Version() != 2 {
				t.Fatalf("second Expire: err=%v version=%d", err, q.Version())
			}
			return
		}
		if !errors.Is(err, shared.ErrIllegalTransition) || q.State() != quote.StateIssued || q.Version() != 1 || q.ExpiredAt(at) {
			t.Fatalf("early Expire: err=%v state=%s version=%d", err, q.State(), q.Version())
		}
	})
}

// FuzzIssueSingleLineNoOverflow: whatever amounts, quantity and rate reach one priced line, Issue either refuses or
// quotes exactly what int64-safe big-integer arithmetic says, and never panics or wraps.
func FuzzIssueSingleLineNoOverflow(f *testing.F) {
	f.Add(int64(1000), 2, int64(500), int64(0), 1000)
	f.Add(int64(shared.MaxMinor), quote.MaxQuantity, int64(shared.MaxMinor), int64(0), tax.MaxRateBasisPoints)
	f.Add(int64(math.MaxInt64), math.MaxInt32, int64(math.MinInt64), int64(-1), -1)
	f.Fuzz(func(t *testing.T, unit int64, qty int, charge, freeOver int64, rate int) {
		tiers := []schedule.TierCharge{}
		for _, tier := range shared.Tiers() {
			tiers = append(tiers, schedule.TierCharge{Tier: tier, Charge: brl(charge), FreeOver: brl(freeOver)})
		}
		s, _, err := schedule.Publish("sch-1", 1, tiers, 0, cur, t0)
		if err != nil {
			return
		}
		table, _, err := tax.Publish("tax-1", 1, []tax.TaxBand{{PostalPrefixFrom: "000", PostalPrefixTo: "999", RateBasisPoints: rate}}, 0, t0)
		if err != nil {
			return
		}
		in := quote.IssueInput{
			ID: "q-1", CartID: "c-1", Currency: cur, TTL: time.Hour, Now: t0, DestinationPostalPrefix: "100",
			Lines:  []quote.LineInput{{CatalogItemID: "sku-1", Quantity: qty, Unit: brl(unit), Priced: true, PriceVersion: 1}},
			Groups: []quote.GroupInput{{GroupNo: 1, OfferID: "off-1", Tier: shared.TierStandard, LineNos: []int{1}}},
		}
		q, _, err := quote.Issue(in, s, table)
		if err != nil {
			return
		}
		goods := new(big.Int).Mul(big.NewInt(unit), big.NewInt(int64(qty)))
		base := new(big.Int).Add(goods, big.NewInt(q.Groups()[0].DeliveryCharge.AmountMinor))
		wantTax := new(big.Int).Mul(base, big.NewInt(int64(rate)))
		wantTax.Add(wantTax, big.NewInt(5000)).Div(wantTax, big.NewInt(10000))
		if big.NewInt(q.TaxMinor()).Cmp(wantTax) != 0 || big.NewInt(q.TotalMinor()).Cmp(base.Add(base, wantTax)) != 0 || q.TaxMinor() < 0 {
			t.Fatalf("unit %d qty %d charge %d rate %d: tax %d total %d", unit, qty, charge, rate, q.TaxMinor(), q.TotalMinor())
		}
	})
}
