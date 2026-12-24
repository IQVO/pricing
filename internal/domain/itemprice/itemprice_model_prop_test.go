package itemprice_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/pricing/internal/domain/itemprice"
	"github.com/IQVO/pricing/internal/domain/shared"
)

type propSale struct {
	id       string
	price    int64
	from, to time.Time
}

// propModel is the oracle of one ItemPrice. It keeps the documented rules only: the effective price is the lowest
// active sale else the list price; ItemPriceChanged is raised exactly when the published view (list, effective, sale
// end) differs from the last published one; every command that is accepted moves the version by one; a refused
// command changes nothing; a withdrawn price is never revived.
type propModel struct {
	p         *itemprice.ItemPrice
	now       time.Time
	active    bool
	list      int64
	sales     []propSale // windows held: those live at the last ScheduleSale plus later ones
	version   int64
	evaluated time.Time
	pub       itemprice.View
	seq       int
	cov       *modelCoverage
}

func (m *propModel) inputs(cat itemprice.CatalogState) itemprice.Inputs {
	return itemprice.Inputs{Currency: cur, Catalog: cat, Now: m.now}
}

func (m *propModel) wantView() itemprice.View {
	v := itemprice.View{ListMinor: m.list, EffectiveMinor: m.list}
	for _, s := range m.sales {
		if !m.now.Before(s.from) && m.now.Before(s.to) && s.price < v.EffectiveMinor {
			v.EffectiveMinor, v.SaleEndsAt = s.price, s.to
		}
	}
	return v
}

// settled checks the events of an accepted command against the published-view rule.
func (m *propModel) settled(t *rapid.T, what string, events []shared.Event) {
	m.version++
	m.evaluated = m.now
	v := m.wantView()
	m.cov.ran("ok:" + what)
	if v == m.pub {
		if len(events) != 0 {
			t.Fatalf("%s raised %d events though the published view did not move", what, len(events))
		}
		m.cov.ran("quiet:" + what)
		return
	}
	// the expected event is built from the model alone: the subject is the id the model created the item with
	want := []shared.Event{itemprice.ItemPriceChanged{
		Header:        shared.Header{Version: m.version, At: m.now},
		CatalogItemID: propItemID, Currency: cur,
		ListPriceMinor: v.ListMinor, EffectivePriceMinor: v.EffectiveMinor, SaleEndsAt: v.SaleEndsAt,
	}}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("%s raised %+v, want %+v (published before %+v)", what, events, want, m.pub)
	}
	m.cov.ran("event:" + what)
	m.pub = v
}

// propItemID is the catalogItemId every model run creates its item with.
const propItemID itemprice.ID = "sku-1"

// refused checks a refusal (an error from the allowed set, no event) and records which kind it was.
func (m *propModel) refused(t *rapid.T, what string, err error, events []shared.Event, allowed ...error) {
	t.Helper()
	m.cov.ran("refused:" + what + ":" + propRefused(t, what, err, events, allowed...).Error())
}

// propRefused checks a refusal: no event, and the error is the FIRST of the refusals the model predicts (the model
// lists them in the order the documented rules apply: state, catalogue, amount, currency, bounds, price, overlap).
func propRefused(t *rapid.T, what string, err error, events []shared.Event, predicted ...error) error {
	t.Helper()
	if err == nil || len(events) != 0 {
		t.Fatalf("%s: err = %v with %d events, want a refusal", what, err, len(events))
	}
	if !errors.Is(err, predicted[0]) {
		t.Fatalf("%s: err = %v, want %v (all predicted: %v)", what, err, predicted[0], predicted)
	}
	return predicted[0]
}

// advance moves the clock forward by whole hours (so it lands exactly on window boundaries), by minutes, or not at
// all (the same instant twice).
func (m *propModel) advance(t *rapid.T) {
	if rapid.Bool().Draw(t, "wholeHours") {
		m.now = m.now.Add(time.Duration(rapid.IntRange(0, 6).Draw(t, "hours")) * time.Hour)
		return
	}
	m.now = m.now.Add(time.Duration(rapid.IntRange(0, 240).Draw(t, "minutes")) * time.Minute)
}

// propFault returns "" for half the commands (a command drawn from the valid region, so accepted commands, boundaries
// and deep states are common) and otherwise exactly ONE fault from faults, so every documented refusal is reached
// often rather than masked by an earlier one.
func propFault(t *rapid.T, faults ...string) string {
	if rapid.Bool().Draw(t, "faulty") {
		return rapid.SampledFrom(faults).Draw(t, "fault")
	}
	return ""
}

func propBadCatalog(t *rapid.T) itemprice.CatalogState {
	return rapid.SampledFrom([]itemprice.CatalogState{itemprice.CatalogDiscontinued, itemprice.CatalogUnknown}).Draw(t, "catalog")
}

// drawSetList draws the next list price (above every held sale, or the current one) with at most one fault.
func (m *propModel) drawSetList(t *rapid.T) (itemprice.CatalogState, shared.Money) {
	cat, currency := itemprice.CatalogActive, cur
	lo := m.highestSale() + 1
	amount := rapid.OneOf(rapid.Int64Range(lo, max(lo, 300)), rapid.Just(m.list)).Draw(t, "amount")
	switch propFault(t, "catalog", "negative", "currency", "overMax", "notAboveSale", "notAboveSale", "notAboveSale", "notAboveSale") {
	case "catalog":
		cat = propBadCatalog(t)
	case "negative":
		amount = -rapid.Int64Range(1, shared.MaxMinor).Draw(t, "negative")
	case "currency":
		currency = "USD"
	case "overMax":
		amount = shared.MaxMinor + rapid.Int64Range(1, 2).Draw(t, "over")
	case "notAboveSale": // equal to a held sale price is the boundary of ErrSaleNotBelowList
		if len(m.sales) > 0 {
			amount = rapid.SampledFrom(m.sales).Draw(t, "heldSale").price - rapid.Int64Range(0, 1).Draw(t, "belowBy")
		}
	}
	return cat, shared.Money{AmountMinor: amount, Currency: currency}
}

// predictMoney lists the refusals every command shares, in the order the rules apply: a withdrawn price, the
// catalogue view, then the amount (negative, foreign currency, above MaxMinor).
func (m *propModel) predictMoney(cat itemprice.CatalogState, money shared.Money) []error {
	var want []error
	if !m.active {
		want = append(want, shared.ErrIllegalTransition)
	}
	if cat != itemprice.CatalogActive {
		want = append(want, itemprice.ErrUnknownCatalogItem)
	}
	if money.AmountMinor < 0 {
		want = append(want, shared.ErrNegativeAmount)
	}
	if money.Currency != cur {
		want = append(want, shared.ErrCurrencyMismatch)
	}
	if money.AmountMinor > shared.MaxMinor {
		want = append(want, shared.ErrValidation)
	}
	return want
}

func (m *propModel) setList(t *rapid.T) {
	cat, money := m.drawSetList(t)
	events, err := m.p.SetListPrice(money, m.inputs(cat))
	allowed := m.predictMoney(cat, money)
	for _, s := range m.sales {
		if s.price >= money.AmountMinor {
			allowed = append(allowed, itemprice.ErrSaleNotBelowList)
		}
	}
	if len(allowed) > 0 {
		m.refused(t, "SetListPrice", err, events, allowed...)
		return
	}
	if err != nil {
		t.Fatalf("SetListPrice(%d): %v", money.AmountMinor, err)
	}
	m.list = money.AmountMinor
	m.settled(t, "SetListPrice", events)
}

func (m *propModel) highestSale() int64 {
	top := int64(-1)
	for _, s := range m.sales {
		top = max(top, s.price)
	}
	return top
}

func (m *propModel) liveSales() []propSale {
	var live []propSale
	for _, s := range m.sales {
		if s.to.After(m.now) {
			live = append(live, s)
		}
	}
	return live
}

// drawWindow draws the next window (in the future or open now, touching a live one sometimes) with at most one fault.
func (m *propModel) drawWindow(t *rapid.T) (itemprice.CatalogState, propSale, shared.Money) {
	cat, currency := itemprice.CatalogActive, cur
	m.seq++
	w := propSale{id: fmt.Sprintf("sale-%d", m.seq), price: rapid.Int64Range(0, max(m.list-1, 0)).Draw(t, "price")}
	// whole-hour offsets from the clock, so windows start and end exactly on the instants the clock visits
	w.from = m.now.Add(hours(rapid.IntRange(-2, 5).Draw(t, "fromH")))
	live := m.liveSales()
	if len(live) > 0 && rapid.IntRange(0, 2).Draw(t, "touchLive") == 0 {
		w.from = rapid.SampledFrom(live).Draw(t, "neighbour").to // touching a live window's end is legal
	}
	w.to = w.from.Add(hours(rapid.IntRange(1, 6).Draw(t, "durH")))
	switch propFault(t, "catalog", "negative", "currency", "overMax", "emptyWindow", "ended", "notBelow", "overlap") {
	case "catalog":
		cat = propBadCatalog(t)
	case "negative":
		w.price = -rapid.Int64Range(1, 1000).Draw(t, "negative")
	case "currency":
		currency = "USD"
	case "overMax":
		w.price = shared.MaxMinor + 1
	case "emptyWindow":
		w.to = w.from.Add(-hours(rapid.IntRange(0, 1).Draw(t, "backH")))
	case "ended": // ending exactly now is already ended
		w.to = m.now.Add(-hours(rapid.IntRange(0, 2).Draw(t, "agoH")))
		w.from = w.to.Add(-time.Hour)
	case "notBelow": // equal to the list price is the boundary
		w.price = m.list + rapid.Int64Range(0, 1).Draw(t, "aboveBy")
	case "overlap": // starting inside a live window
		if len(live) > 0 {
			o := rapid.SampledFrom(live).Draw(t, "overlapped")
			w.from = o.to.Add(-hours(rapid.IntRange(1, int(o.to.Sub(o.from)/time.Hour)).Draw(t, "intoH")))
			w.to = w.from.Add(time.Hour)
		}
	}
	return cat, w, shared.Money{AmountMinor: w.price, Currency: currency}
}

func (m *propModel) schedule(t *rapid.T) {
	cat, w, money := m.drawWindow(t)
	events, err := m.p.ScheduleSale(itemprice.SaleWindow{SaleID: w.id, Price: money, From: w.from, To: w.to}, m.inputs(cat))
	live := m.liveSales()
	allowed := m.predictMoney(cat, money)
	if !w.to.After(w.from) || !w.to.After(m.now) {
		allowed = append(allowed, shared.ErrValidation)
	}
	if w.price >= m.list {
		allowed = append(allowed, itemprice.ErrSaleNotBelowList)
	}
	if len(live) >= itemprice.MaxSales {
		allowed = append(allowed, shared.ErrValidation)
	}
	for _, o := range live {
		if w.from.Before(o.to) && o.from.Before(w.to) {
			allowed = append(allowed, itemprice.ErrOverlappingSaleWindow)
		}
	}
	if len(allowed) > 0 {
		m.refused(t, "ScheduleSale", err, events, allowed...)
		return
	}
	if err != nil {
		t.Fatalf("ScheduleSale(%+v): %v", w, err)
	}
	live = append(live, w)
	m.sales = live
	m.settled(t, "ScheduleSale", events)
}

func (m *propModel) cancel(t *rapid.T) {
	ids := []string{"sale-unknown"}
	for _, s := range m.sales {
		ids = append(ids, s.id)
	}
	id := rapid.SampledFrom(ids).Draw(t, "saleId")
	events, err := m.p.CancelSale(id, m.now)
	i := slices.IndexFunc(m.sales, func(s propSale) bool { return s.id == id })
	switch {
	case !m.active:
		m.refused(t, "CancelSale", err, events, shared.ErrIllegalTransition)
	case i < 0:
		m.refused(t, "CancelSale", err, events, itemprice.ErrUnknownSale)
	default:
		if err != nil {
			t.Fatalf("CancelSale(%s): %v", id, err)
		}
		m.sales = slices.Delete(m.sales, i, i+1)
		m.settled(t, "CancelSale", events)
	}
}

// reevaluate is the boundary policy: it publishes at most once per instant, so running it again for the same
// instant raises nothing.
func (m *propModel) reevaluate(t *rapid.T) {
	// the policy runs when a boundary is due: in half the runs the clock first moves to the model's next boundary
	if b := m.wantBoundary(); b.After(m.now) && rapid.Bool().Draw(t, "toBoundary") {
		m.now = b
	}
	events, err := m.p.Reevaluate(m.now)
	if !m.active {
		m.refused(t, "Reevaluate", err, events, shared.ErrIllegalTransition)
		return
	}
	if err != nil {
		t.Fatalf("Reevaluate: %v", err)
	}
	m.settled(t, "Reevaluate", events)
	again, err := m.p.Reevaluate(m.now)
	if err != nil {
		t.Fatalf("second Reevaluate: %v", err)
	}
	m.settled(t, "second Reevaluate (idempotent)", again)
}

func (m *propModel) withdraw(t *rapid.T) {
	if rapid.IntRange(0, 39).Draw(t, "dice") != 0 && m.active { // withdrawal ends the interesting part of a run
		return
	}
	events, err := m.p.WithdrawPrice(m.now)
	if !m.active {
		m.refused(t, "WithdrawPrice", err, events, shared.ErrIllegalTransition)
		return
	}
	m.version++
	m.evaluated = m.now
	m.active = false
	want := []shared.Event{itemprice.ItemPriceWithdrawn{Header: shared.Header{Version: m.version, At: m.now}, CatalogItemID: propItemID}}
	if err != nil || !reflect.DeepEqual(events, want) {
		t.Fatalf("WithdrawPrice: events=%+v err=%v, want %+v", events, err, want)
	}
	m.cov.ran("ok:WithdrawPrice")
}

func (m *propModel) wantBoundary() time.Time {
	var next time.Time
	if !m.active {
		return next
	}
	for _, s := range m.sales {
		for _, at := range []time.Time{s.from, s.to} {
			if at.After(m.evaluated) && (next.IsZero() || at.Before(next)) {
				next = at
			}
		}
	}
	return next
}

func (m *propModel) checkSales(t *rapid.T) {
	sales := m.p.Sales()
	if len(sales) != len(m.sales) || !slices.IsSortedFunc(sales, func(a, b itemprice.SaleWindow) int { return a.From.Compare(b.From) }) {
		t.Fatalf("sales = %+v, oracle holds %d", sales, len(m.sales))
	}
	for _, s := range sales {
		if s.Price.AmountMinor >= m.list || s.Price.AmountMinor < 0 || !s.To.After(s.From) {
			t.Fatalf("sale %+v breaks an invariant (list %d)", s, m.list)
		}
	}
}

// check holds after every step: the aggregate agrees with the oracle and its own invariants.
func (m *propModel) check(t *rapid.T) {
	p := m.p
	if p.Version() != m.version || (p.State() == itemprice.StateActive) != m.active || p.ListPrice().AmountMinor != m.list || !p.EvaluatedAt().Equal(m.evaluated) {
		t.Fatalf("aggregate = version %d state %s list %d evaluated %v; oracle = version %d active %v list %d evaluated %v",
			p.Version(), p.State(), p.ListPrice().AmountMinor, p.EvaluatedAt(), m.version, m.active, m.list, m.evaluated)
	}
	m.checkSales(t)
	eff := p.EffectivePrice(m.now)
	if want := m.wantView().EffectiveMinor; eff.AmountMinor != want || eff.AmountMinor > m.list || eff.Currency != cur {
		t.Fatalf("EffectivePrice = %+v, want %d (list %d)", eff, want, m.list)
	}
	if got, want := p.NextBoundary(), m.wantBoundary(); !got.Equal(want) {
		t.Fatalf("NextBoundary = %v, want %v", got, want)
	}
	snap := p.Snapshot()
	back, err := itemprice.Restore(snap)
	if err != nil || !reflect.DeepEqual(back.Snapshot(), snap) {
		t.Fatalf("Snapshot/Restore round trip: %v", err)
	}
}

// state names the model state for the coverage twin: withdrawn, on sale (a live window wins) or at the list price.
func (m *propModel) state() string {
	switch {
	case !m.active:
		return "WITHDRAWN"
	case m.wantView().EffectiveMinor < m.list:
		return "ON_SALE"
	default:
		return "AT_LIST"
	}
}

// runItemPriceModel runs random command sequences (list price changes, sale windows scheduled in the past, present
// and future, cancellations, boundary re-evaluations, withdrawal, with the clock moving forward) against the oracle
// above. Illegal commands (any command on a withdrawn price, an unknown sale, a discontinued item, a sale not below
// the list, overlapping windows, foreign currency, negative or oversized amounts) are drawn on purpose: each must be
// refused with its documented error and leave the aggregate as the model holds it (checked after every step).
func runItemPriceModel(t *testing.T, cov *modelCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		now := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
		list := rapid.Int64Range(1, 300).Draw(t, "initialList")
		if rapid.IntRange(0, 4).Draw(t, "freeItem") == 0 {
			list = 0 // a free item raises no event on Create (Observation in PBT.md)
		}
		p, events, err := itemprice.Create(propItemID, shared.Money{AmountMinor: list, Currency: cur}, itemprice.Inputs{Currency: cur, Catalog: itemprice.CatalogActive, Now: now})
		if err != nil {
			t.Fatal(err)
		}
		m := &propModel{p: p, now: now, active: true, list: list, cov: cov}
		m.settled(t, "Create", events)
		m.check(t)
		cov.repeat(t, map[string]func(*rapid.T){
			"advance": m.advance, "setList": m.setList, "schedule": m.schedule, "cancel": m.cancel,
			"reevaluate": m.reevaluate, "withdraw": m.withdraw,
		}, m.check, m.state)
	})
}

// TestItemPriceFollowsItsModelProp is the model-based test of the ItemPrice aggregate.
func TestItemPriceFollowsItsModelProp(t *testing.T) { runItemPriceModel(t, nil) }

// TestItemPriceModelPropCoverage: at rapid's default 100 checks the generator runs every command, reaches every
// state, gets every command accepted with and without an event, and draws every documented refusal.
func TestItemPriceModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	runItemPriceModel(t, cov)
	illegal, unknownCatalog := shared.ErrIllegalTransition.Error(), itemprice.ErrUnknownCatalogItem.Error()
	cov.require(t, []string{
		"event:Create", "quiet:Create",
		"event:SetListPrice", "quiet:SetListPrice", "event:ScheduleSale", "quiet:ScheduleSale",
		"event:CancelSale", "quiet:CancelSale", "event:Reevaluate", "quiet:Reevaluate", "ok:WithdrawPrice",
		"refused:SetListPrice:" + illegal, "refused:SetListPrice:" + unknownCatalog,
		"refused:SetListPrice:" + shared.ErrNegativeAmount.Error(), "refused:SetListPrice:" + shared.ErrCurrencyMismatch.Error(),
		"refused:SetListPrice:" + shared.ErrValidation.Error(), "refused:SetListPrice:" + itemprice.ErrSaleNotBelowList.Error(),
		"refused:ScheduleSale:" + illegal, "refused:ScheduleSale:" + unknownCatalog, "refused:ScheduleSale:" + shared.ErrValidation.Error(),
		"refused:ScheduleSale:" + itemprice.ErrSaleNotBelowList.Error(), "refused:ScheduleSale:" + itemprice.ErrOverlappingSaleWindow.Error(),
		"refused:CancelSale:" + illegal, "refused:CancelSale:" + itemprice.ErrUnknownSale.Error(),
		"refused:Reevaluate:" + illegal, "refused:WithdrawPrice:" + illegal,
	}, []string{"AT_LIST", "ON_SALE", "WITHDRAWN"})
}

// TestScheduleSaleHoldsAtMostMaxSalesLiveWindowsProp: after MaxSales back-to-back windows, one more is refused whatever
// its position; once the clock passes the first ones they stop counting and the item accepts new windows again.
func TestScheduleSaleHoldsAtMostMaxSalesLiveWindowsProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		now := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
		in := itemprice.Inputs{Currency: cur, Catalog: itemprice.CatalogActive, Now: now}
		p, _, err := itemprice.Create("sku-1", shared.Money{AmountMinor: 1000, Currency: cur}, in)
		if err != nil {
			t.Fatal(err)
		}
		hour := func(h int) time.Time { return now.Add(time.Duration(h) * time.Hour) }
		for i := 0; i < itemprice.MaxSales; i++ {
			w := itemprice.SaleWindow{SaleID: fmt.Sprintf("s-%d", i), Price: shared.Money{AmountMinor: 500, Currency: cur}, From: hour(i), To: hour(i + 1)}
			if _, err := p.ScheduleSale(w, in); err != nil {
				t.Fatalf("window %d: %v", i, err)
			}
		}
		start := rapid.IntRange(itemprice.MaxSales, itemprice.MaxSales+10).Draw(t, "start")
		extra := itemprice.SaleWindow{SaleID: "extra", Price: shared.Money{AmountMinor: 400, Currency: cur}, From: hour(start), To: hour(start + 1)}
		if _, err := p.ScheduleSale(extra, in); !errors.Is(err, shared.ErrValidation) {
			t.Fatalf("window %d over the cap: err = %v, want ErrValidation", itemprice.MaxSales, err)
		}
		in.Now = hour(rapid.IntRange(1, itemprice.MaxSales).Draw(t, "later"))
		if _, err := p.ScheduleSale(extra, in); err != nil {
			t.Fatalf("after %v the earlier windows no longer count: %v", in.Now, err)
		}
	})
}
