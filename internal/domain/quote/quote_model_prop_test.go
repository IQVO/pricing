package quote_test

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/pricing/internal/domain/quote"
	"github.com/IQVO/pricing/internal/domain/schedule"
	"github.com/IQVO/pricing/internal/domain/shared"
	"github.com/IQVO/pricing/internal/domain/tax"
)

// The quote model below runs against a fixed schedule and table whose numbers it keeps on its own (it never asks the
// aggregates for them): the classic tiers with two free-over thresholds, and two tax bands plus an untaxed gap.
var (
	qmCharges  = map[shared.Tier]int64{shared.TierSameDay: 2990, shared.TierNextDay: 1490, shared.TierTwoDay: 990, shared.TierStandard: 500}
	qmFreeOver = map[shared.Tier]int64{shared.TierNextDay: 30000, shared.TierStandard: 15000}
	qmRates    = []struct {
		from, to string
		rate     int64
	}{{"000", "499", 1000}, {"500", "899", 250}}
	qmPrefixes = []string{"000", "250", "499", "500", "899", "900", "999", "A1Z"}
	qmTTLs     = []time.Duration{time.Minute, 15 * time.Minute, 2 * time.Hour}
)

func qmSchedule(t *rapid.T) *schedule.DeliveryChargeSchedule {
	var tiers []schedule.TierCharge
	for tier, c := range qmCharges {
		tc := schedule.TierCharge{Tier: tier, Charge: brl(c)}
		if free, ok := qmFreeOver[tier]; ok {
			tc.FreeOver = brl(free)
		}
		tiers = append(tiers, tc)
	}
	s, _, err := schedule.Publish("sch-1", 7, tiers, 0, cur, t0)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func qmTable(t *rapid.T) *tax.TaxTable {
	var bands []tax.TaxBand
	for _, b := range qmRates {
		bands = append(bands, tax.TaxBand{PostalPrefixFrom: b.from, PostalPrefixTo: b.to, RateBasisPoints: int(b.rate)})
	}
	tt, _, err := tax.Publish("tax-1", 3, bands, 0, t0)
	if err != nil {
		t.Fatal(err)
	}
	return tt
}

// qmQuote is what the model knows about one issued quote.
type qmQuote struct {
	q         *quote.PriceQuote
	id        quote.ID
	cartID    string
	expired   bool
	issuedAt  time.Time
	expiresAt time.Time
	total     int64
}

// quoteModel drives Issue / Expire / ExpiredAt with the clock moving forward and predicts every answer: the quote's
// money (line totals, delivery per group with free-over, tax rounded half up on goods plus delivery), the single
// PriceQuoteIssued, refusals for every defect the checkout could hand over, and the ISSUED -> EXPIRED lifecycle
// (legal only once expiresAt passed, a second Expire is a no-op, version 1 then 2, no event).
type quoteModel struct {
	cov    *modelCoverage
	now    time.Time
	sched  *schedule.DeliveryChargeSchedule
	table  *tax.TaxTable
	quotes []*qmQuote
	seq    int
}

// qmRate is the model's tax lookup: a linear scan of the bands; a prefix in no band is untaxed.
func qmRate(prefix string) int64 {
	for _, b := range qmRates {
		if prefix >= b.from && prefix <= b.to {
			return b.rate
		}
	}
	return 0
}

// qmTaxOf rounds base * rate / 10000 half up, written as quotient and remainder.
func qmTaxOf(base, rate int64) int64 {
	q, r := base*rate/10000, base*rate%10000
	if 2*r >= 10000 {
		q++
	}
	return q
}

// qmDraft is a valid IssueInput (one or two lines, one group per line, or both lines in one group) plus the fault
// injected into it, if any.
type qmDraft struct {
	in      quote.IssueInput
	noSched bool
	noTable bool
	fault   string
}

func (m *quoteModel) draft(t *rapid.T) qmDraft {
	m.seq++
	n := rapid.IntRange(1, 2).Draw(t, "lines")
	in := quote.IssueInput{
		ID: quote.ID(fmt.Sprintf("q-%d", m.seq)), CartID: fmt.Sprintf("cart-%d", m.seq), Currency: cur, Now: m.now,
		DestinationPostalPrefix: rapid.SampledFrom(qmPrefixes).Draw(t, "prefix"), TTL: rapid.SampledFrom(qmTTLs).Draw(t, "ttl"),
	}
	for i := 1; i <= n; i++ {
		in.Lines = append(in.Lines, quote.LineInput{
			CatalogItemID: fmt.Sprintf("sku-%d", i), Quantity: rapid.SampledFrom([]int{1, 2, 7, quote.MaxQuantity}).Draw(t, "qty"),
			Unit: brl(rapid.SampledFrom([]int64{0, 1, 999, 7500, 15000}).Draw(t, "unit")), Priced: true, PriceVersion: int64(i),
		})
	}
	tiers := []shared.Tier{shared.TierSameDay, shared.TierNextDay, shared.TierTwoDay, shared.TierStandard, shared.TierConsolidated}
	if n == 2 && rapid.Bool().Draw(t, "oneGroup") {
		in.Groups = []quote.GroupInput{{GroupNo: 1, OfferID: "off-1", Tier: rapid.SampledFrom(tiers).Draw(t, "tier"), LineNos: []int{1, 2}}}
	} else {
		for i := 1; i <= n; i++ {
			in.Groups = append(in.Groups, quote.GroupInput{GroupNo: i, OfferID: fmt.Sprintf("off-%d", i), Tier: rapid.SampledFrom(tiers).Draw(t, "tier"), LineNos: []int{i}})
		}
	}
	d := qmDraft{in: in}
	d.fault = propFaultOf(t, "badId", "empty", "badPrefix", "ttl", "noSchedule", "noTable", "qty", "unpriced", "currency", "duplicate", "ungrouped", "badTier")
	d.inject()
	return d
}

// propFaultOf returns "" for half the draws and one of faults otherwise.
func propFaultOf(t *rapid.T, faults ...string) string {
	if rapid.Bool().Draw(t, "faulty") {
		return rapid.SampledFrom(faults).Draw(t, "fault")
	}
	return ""
}

// inject applies the fault and returns nothing: the model predicts the refusal from the fault name alone.
func (d *qmDraft) inject() {
	in := &d.in
	switch d.fault {
	case "badId":
		in.CartID = ""
	case "empty":
		in.Lines, in.Groups = nil, []quote.GroupInput{{GroupNo: 1, OfferID: "off-1", Tier: shared.TierStandard, LineNos: []int{1}}}
	case "badPrefix":
		in.DestinationPostalPrefix = "ab1"
	case "ttl":
		in.TTL = 0
	case "noSchedule":
		d.noSched = true
	case "noTable":
		d.noTable = true
	case "qty":
		in.Lines[0].Quantity = []int{0, quote.MaxQuantity + 1}[len(in.Lines)-1]
	case "unpriced":
		in.Lines[len(in.Lines)-1].Priced = false
	case "currency":
		in.Lines[0].Unit.Currency = "USD"
	case "duplicate":
		in.Lines = append(in.Lines, in.Lines[0])
		in.Groups[0].LineNos = append(in.Groups[0].LineNos, len(in.Lines))
	case "ungrouped":
		in.Lines = append(in.Lines, quote.LineInput{CatalogItemID: "sku-extra", Quantity: 1, Unit: brl(1), Priced: true, PriceVersion: 1})
	case "badTier":
		in.Groups[0].Tier = "OVERNIGHT"
	}
}

// qmWantErr is the documented refusal of each fault.
var qmWantErr = map[string]error{
	"badId": shared.ErrValidation, "empty": quote.ErrEmptyQuote, "badPrefix": shared.ErrValidation, "ttl": shared.ErrValidation,
	"noSchedule": quote.ErrNoChargeSchedule, "noTable": quote.ErrNoTaxTable, "qty": shared.ErrValidation,
	"unpriced": quote.ErrItemNotPriced, "currency": shared.ErrCurrencyMismatch, "duplicate": shared.ErrValidation,
	"ungrouped": shared.ErrValidation, "badTier": shared.ErrValidation,
}

// qmTotal is the model's price of a valid draft: goods, delivery per group (free once its goods reach the tier's
// threshold, CONSOLIDATED free when undeclared), tax on goods plus delivery.
func qmTotal(in quote.IssueInput) int64 {
	var goods, delivery int64
	for _, g := range in.Groups {
		var groupGoods int64
		for _, no := range g.LineNos {
			l := in.Lines[no-1]
			groupGoods += l.Unit.AmountMinor * int64(l.Quantity)
		}
		goods += groupGoods
		if free, ok := qmFreeOver[g.Tier]; !ok || groupGoods < free {
			delivery += qmCharges[g.Tier]
		}
	}
	return goods + delivery + qmTaxOf(goods+delivery, qmRate(in.DestinationPostalPrefix))
}

func (m *quoteModel) issue(t *rapid.T) {
	d := m.draft(t)
	sched, table := m.sched, m.table
	if d.noSched {
		sched = nil
	}
	if d.noTable {
		table = nil
	}
	q, events, err := quote.Issue(d.in, sched, table)
	if d.fault != "" {
		if !errors.Is(err, qmWantErr[d.fault]) || q != nil || events != nil {
			t.Fatalf("Issue with fault %s: q=%v events=%v err=%v, want %v", d.fault, q, events, err, qmWantErr[d.fault])
		}
		m.cov.ran("refused:" + d.fault)
		return
	}
	if err != nil {
		t.Fatalf("Issue(%+v): %v", d.in, err)
	}
	mq := &qmQuote{q: q, id: d.in.ID, cartID: d.in.CartID, issuedAt: m.now, expiresAt: m.now.Add(d.in.TTL), total: qmTotal(d.in)}
	want := []shared.Event{quote.PriceQuoteIssued{
		Header: shared.Header{Version: 1, At: m.now}, QuoteID: d.in.ID, CartID: d.in.CartID, Currency: cur, TotalMinor: mq.total, ExpiresAt: mq.expiresAt,
	}}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("Issue raised %+v, want %+v", events, want)
	}
	m.quotes = append(m.quotes, mq)
	m.cov.ran("ok:Issue")
}

// pick draws one issued quote, the newest one most often.
func (m *quoteModel) pick(t *rapid.T) *qmQuote {
	if len(m.quotes) == 0 {
		return nil
	}
	if rapid.Bool().Draw(t, "newest") {
		return m.quotes[len(m.quotes)-1]
	}
	return rapid.SampledFrom(m.quotes).Draw(t, "quote")
}

func (m *quoteModel) expire(t *rapid.T) {
	mq := m.pick(t)
	if mq == nil {
		return
	}
	err := mq.q.Expire(m.now)
	switch {
	case mq.expired:
		if err != nil {
			t.Fatalf("Expire of an EXPIRED quote: %v, want a no-op", err)
		}
		m.cov.ran("noop:Expire")
	case m.now.Before(mq.expiresAt):
		if !errors.Is(err, shared.ErrIllegalTransition) {
			t.Fatalf("Expire at %v before expiresAt %v: %v, want ErrIllegalTransition", m.now, mq.expiresAt, err)
		}
		m.cov.ran("refused:early")
	default:
		if err != nil {
			t.Fatalf("Expire at %v (expiresAt %v): %v", m.now, mq.expiresAt, err)
		}
		mq.expired = true
		m.cov.ran("ok:Expire")
	}
}

// advance moves the clock forward by whole minutes, or exactly onto (or one microsecond before) an expiresAt.
func (m *quoteModel) advance(t *rapid.T) {
	if mq := m.pick(t); mq != nil && mq.expiresAt.After(m.now) && rapid.Bool().Draw(t, "toExpiry") {
		m.now = mq.expiresAt.Add(-time.Duration(rapid.IntRange(0, 1).Draw(t, "beforeUs")) * time.Microsecond)
		return
	}
	m.now = m.now.Add(time.Duration(rapid.IntRange(0, 20).Draw(t, "minutes")) * time.Minute)
}

// qmView is the observable face of a quote.
type qmView struct {
	ID              quote.ID
	CartID          string
	State           quote.State
	Version         int64
	Total           int64
	IssuedAt        time.Time
	ExpiresAt       time.Time
	ScheduleVersion int64
	TaxVersion      int64
	ExpiredNow      bool
}

func viewOfQuote(q *quote.PriceQuote, now time.Time) qmView {
	return qmView{
		ID: q.ID(), CartID: q.CartID(), State: q.State(), Version: q.Version(), Total: q.TotalMinor(),
		IssuedAt: q.IssuedAt(), ExpiresAt: q.ExpiresAt(), ScheduleVersion: q.ScheduleVersion(), TaxVersion: q.TaxTableVersion(),
		ExpiredNow: q.ExpiredAt(now),
	}
}

func (m *quoteModel) want(mq *qmQuote) qmView {
	v := qmView{
		ID: mq.id, CartID: mq.cartID, State: quote.StateIssued, Version: 1, Total: mq.total,
		IssuedAt: mq.issuedAt, ExpiresAt: mq.expiresAt, ScheduleVersion: 7, TaxVersion: 3,
		ExpiredNow: mq.expired || !m.now.Before(mq.expiresAt),
	}
	if mq.expired {
		v.State, v.Version = quote.StateExpired, 2
	}
	return v
}

// check is the invariant: every quote agrees with the model, its total is goods plus delivery plus tax, and it
// survives Snapshot/Restore unchanged.
func (m *quoteModel) check(t *rapid.T) {
	for _, mq := range m.quotes {
		if got, want := viewOfQuote(mq.q, m.now), m.want(mq); got != want {
			t.Fatalf("quote = %+v, model = %+v", got, want)
		}
		snap := mq.q.Snapshot()
		back, err := quote.Restore(snap)
		if err != nil || !reflect.DeepEqual(back.Snapshot(), snap) {
			t.Fatalf("Snapshot/Restore of %s: %v", mq.q.ID(), err)
		}
	}
}

func (m *quoteModel) state() string {
	if len(m.quotes) == 0 {
		return "NONE"
	}
	mq := m.quotes[len(m.quotes)-1]
	switch {
	case mq.expired:
		return "EXPIRED"
	case !m.now.Before(mq.expiresAt):
		return "LAPSED"
	default:
		return "ISSUED"
	}
}

func runQuoteModel(t *testing.T, cov *modelCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		m := &quoteModel{cov: cov, now: t0, sched: qmSchedule(t), table: qmTable(t)}
		cov.repeat(t, map[string]func(*rapid.T){"issue": m.issue, "expire": m.expire, "advance": m.advance}, m.check, m.state)
	})
}

// TestQuoteModelProp is the model-based test of the PriceQuote aggregate.
func TestQuoteModelProp(t *testing.T) { runQuoteModel(t, nil) }

// TestQuoteModelPropCoverage: at rapid's default 100 checks every command runs, every refusal is drawn, and the
// newest quote is seen ISSUED, LAPSED (past expiresAt, not yet expired) and EXPIRED.
func TestQuoteModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	runQuoteModel(t, cov)
	outcomes := []string{"ok:Issue", "ok:Expire", "noop:Expire", "refused:early"}
	for fault := range qmWantErr {
		outcomes = append(outcomes, "refused:"+fault)
	}
	cov.require(t, outcomes, []string{"NONE", "ISSUED", "LAPSED", "EXPIRED"})
}
