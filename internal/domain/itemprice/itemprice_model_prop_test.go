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
	if v == m.pub {
		if len(events) != 0 {
			t.Fatalf("%s raised %d events though the published view did not move", what, len(events))
		}
		return
	}
	if len(events) != 1 {
		t.Fatalf("%s raised %d events, want one ItemPriceChanged for %+v (published %+v)", what, len(events), v, m.pub)
	}
	ev, ok := events[0].(itemprice.ItemPriceChanged)
	if !ok || ev.ListPriceMinor != v.ListMinor || ev.EffectivePriceMinor != v.EffectiveMinor || !ev.SaleEndsAt.Equal(v.SaleEndsAt) ||
		ev.Currency != cur || ev.AggregateVersion() != m.version || !ev.OccurredAt().Equal(m.now) || ev.SubjectID() != string(m.p.ID()) {
		t.Fatalf("%s raised %+v, want view %+v at version %d", what, events[0], v, m.version)
	}
	m.pub = v
}

func propRefused(t *rapid.T, what string, err error, events []shared.Event, allowed ...error) {
	t.Helper()
	if err == nil || len(events) != 0 {
		t.Fatalf("%s: err = %v with %d events, want a refusal", what, err, len(events))
	}
	for _, a := range allowed {
		if errors.Is(err, a) {
			return
		}
	}
	t.Fatalf("%s: err = %v, want one of %v", what, err, allowed)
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

// propWild decides whether a command is drawn from the whole input space (and mostly refused) or from the valid
// region, so that accepted commands, overlaps and boundaries are reached often.
func propWild(t *rapid.T) bool { return rapid.IntRange(0, 3).Draw(t, "wild") == 0 }

func propCatalog(t *rapid.T) itemprice.CatalogState {
	if !propWild(t) {
		return itemprice.CatalogActive
	}
	return rapid.SampledFrom([]itemprice.CatalogState{
		itemprice.CatalogActive, itemprice.CatalogActive, itemprice.CatalogActive, itemprice.CatalogActive,
		itemprice.CatalogDiscontinued, itemprice.CatalogUnknown,
	}).Draw(t, "catalog")
}

func propAmountOf(t *rapid.T, lo, hi int64) int64 {
	if !propWild(t) && lo <= hi {
		return rapid.Int64Range(lo, hi).Draw(t, "amount")
	}
	return rapid.OneOf(
		rapid.Int64Range(-1, max(hi, 0)+1),
		rapid.SampledFrom([]int64{0, shared.MaxMinor, shared.MaxMinor + 1}),
	).Draw(t, "amount")
}

func (m *propModel) setList(t *rapid.T) {
	cat, amount := propCatalog(t), propAmountOf(t, m.highestSale()+1, 300)
	money := shared.Money{AmountMinor: amount, Currency: propCurrency(t)}
	events, err := m.p.SetListPrice(money, m.inputs(cat))
	var allowed []error
	if !m.active {
		allowed = append(allowed, shared.ErrIllegalTransition)
	}
	if cat != itemprice.CatalogActive {
		allowed = append(allowed, itemprice.ErrUnknownCatalogItem)
	}
	if amount < 0 {
		allowed = append(allowed, shared.ErrNegativeAmount)
	}
	if money.Currency != cur {
		allowed = append(allowed, shared.ErrCurrencyMismatch)
	}
	if amount > shared.MaxMinor {
		allowed = append(allowed, shared.ErrValidation)
	}
	for _, s := range m.sales {
		if s.price >= amount {
			allowed = append(allowed, itemprice.ErrSaleNotBelowList)
		}
	}
	if len(allowed) > 0 {
		propRefused(t, "SetListPrice", err, events, allowed...)
		return
	}
	if err != nil {
		t.Fatalf("SetListPrice(%d): %v", amount, err)
	}
	m.list = amount
	m.settled(t, "SetListPrice", events)
}

func propCurrency(t *rapid.T) string {
	if propWild(t) {
		return "USD"
	}
	return cur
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

func (m *propModel) schedule(t *rapid.T) {
	cat := propCatalog(t)
	m.seq++
	w := propSale{
		id:    fmt.Sprintf("sale-%d", m.seq),
		price: propAmountOf(t, 0, m.list-1),
	}
	// whole-hour offsets from the clock, so windows start and end exactly on the instants the clock visits
	w.from = m.now.Add(time.Duration(rapid.IntRange(-3, 5).Draw(t, "fromH")) * time.Hour)
	w.to = w.from.Add(time.Duration(rapid.IntRange(-1, 6).Draw(t, "durH")) * time.Hour)
	money := shared.Money{AmountMinor: w.price, Currency: propCurrency(t)}
	events, err := m.p.ScheduleSale(itemprice.SaleWindow{SaleID: w.id, Price: money, From: w.from, To: w.to}, m.inputs(cat))
	live := m.liveSales()
	var allowed []error
	if !m.active {
		allowed = append(allowed, shared.ErrIllegalTransition)
	}
	if cat != itemprice.CatalogActive {
		allowed = append(allowed, itemprice.ErrUnknownCatalogItem)
	}
	if w.price < 0 {
		allowed = append(allowed, shared.ErrNegativeAmount)
	}
	if money.Currency != cur {
		allowed = append(allowed, shared.ErrCurrencyMismatch)
	}
	if w.price > shared.MaxMinor || !w.to.After(w.from) || !w.to.After(m.now) || len(live) >= itemprice.MaxSales {
		allowed = append(allowed, shared.ErrValidation)
	}
	if w.price >= m.list {
		allowed = append(allowed, itemprice.ErrSaleNotBelowList)
	}
	for _, o := range live {
		if w.from.Before(o.to) && o.from.Before(w.to) {
			allowed = append(allowed, itemprice.ErrOverlappingSaleWindow)
		}
	}
	if len(allowed) > 0 {
		propRefused(t, "ScheduleSale", err, events, allowed...)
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
		propRefused(t, "CancelSale", err, events, shared.ErrIllegalTransition)
	case i < 0:
		propRefused(t, "CancelSale", err, events, itemprice.ErrUnknownSale)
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
	events, err := m.p.Reevaluate(m.now)
	if !m.active {
		propRefused(t, "Reevaluate", err, events, shared.ErrIllegalTransition)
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
	if rapid.IntRange(0, 5).Draw(t, "dice") != 0 && m.active { // withdrawal ends the interesting part of a run
		return
	}
	events, err := m.p.WithdrawPrice(m.now)
	if !m.active {
		propRefused(t, "WithdrawPrice", err, events, shared.ErrIllegalTransition)
		return
	}
	m.version++
	m.evaluated = m.now
	m.active = false
	ev, ok := events[0].(itemprice.ItemPriceWithdrawn)
	if err != nil || len(events) != 1 || !ok || ev.AggregateVersion() != m.version || ev.SubjectID() != string(m.p.ID()) {
		t.Fatalf("WithdrawPrice: events=%+v err=%v, want one ItemPriceWithdrawn at version %d", events, err, m.version)
	}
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

// TestItemPriceFollowsItsModel runs random command sequences (list price changes, sale windows scheduled in the
// past, present and future, cancellations, boundary re-evaluations, withdrawal, with the clock moving forward)
// against the oracle above.
func TestItemPriceFollowsItsModel(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		now := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
		list := rapid.OneOf(rapid.Int64Range(1, 300), rapid.Int64Range(0, 300)).Draw(t, "initialList")
		p, events, err := itemprice.Create("sku-1", shared.Money{AmountMinor: list, Currency: cur}, itemprice.Inputs{Currency: cur, Catalog: itemprice.CatalogActive, Now: now})
		if err != nil {
			t.Fatal(err)
		}
		m := &propModel{p: p, now: now, active: true, list: list}
		m.settled(t, "Create", events)
		m.check(t)
		t.Repeat(map[string]func(*rapid.T){
			"advance": m.advance, "setList": m.setList, "schedule": m.schedule, "cancel": m.cancel,
			"reevaluate": m.reevaluate, "withdraw": m.withdraw, "": m.check,
		})
	})
}

// TestScheduleSaleHoldsAtMostMaxSalesLiveWindows: after MaxSales back-to-back windows, one more is refused whatever
// its position; once the clock passes the first ones they stop counting and the item accepts new windows again.
func TestScheduleSaleHoldsAtMostMaxSalesLiveWindows(t *testing.T) {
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
