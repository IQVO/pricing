package usecases_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/pricing/internal/adapters/kafka/cloudevents"
	"github.com/IQVO/pricing/internal/adapters/outbound/kafka"
	"github.com/IQVO/pricing/internal/adapters/outbound/memory"
	"github.com/IQVO/pricing/internal/application/ports"
	"github.com/IQVO/pricing/internal/application/usecases"
	"github.com/IQVO/pricing/internal/domain/itemprice"
	"github.com/IQVO/pricing/internal/domain/quote"
	"github.com/IQVO/pricing/internal/domain/schedule"
	"github.com/IQVO/pricing/internal/domain/shared"
	"github.com/IQVO/pricing/internal/domain/tax"
)

// The CloudEvents types the service publishes, as the contract (ADR 0004) spells them.
const (
	svcTypeChanged   = "com.retailnetwork.storefront.pricing.itemprice.ItemPriceChanged"
	svcTypeWithdrawn = "com.retailnetwork.storefront.pricing.itemprice.ItemPriceWithdrawn"
	svcTypeSchedule  = "com.retailnetwork.storefront.pricing.deliverychargeschedule.DeliveryChargeScheduleChanged"
	svcTypeTax       = "com.retailnetwork.storefront.pricing.taxtable.TaxTableChanged"
	svcTypeQuote     = "com.retailnetwork.storefront.pricing.pricequote.PriceQuoteIssued"
	svcQuoteTTL      = 15 * time.Minute
)

// svcItems are the catalogue items of the model; "" is an id no consumed event may carry.
var svcItems = []string{"sku-1", "sku-2"}

// svcWire is one CloudEvent as a consumer reads it off the topic.
type svcWire struct{ typ, subject string }

func svcWireKey(w svcWire) string { return w.typ + "|" + w.subject }

// svcSale is one held sale window in the model.
type svcSale struct {
	id       string
	price    int64
	from, to time.Time
}

// svcItem is the model of one item price: its list price, held windows, version, the instant it was last
// evaluated and the view it last published.
type svcItem struct {
	active    bool
	list      int64
	sales     []svcSale
	version   int64
	evaluated time.Time
	pubList   int64
	pubEff    int64
	pubEnd    time.Time
}

// effective is the model's price at the instant: the window active then (windows never overlap), else the list.
func (it *svcItem) effective(at time.Time) (int64, time.Time) {
	for _, s := range it.sales {
		if !at.Before(s.from) && at.Before(s.to) && s.price < it.list {
			return s.price, s.to
		}
	}
	return it.list, time.Time{}
}

// svcQuote is the model of one issued quote.
type svcQuote struct {
	expiresAt time.Time
	expired   bool
}

// serviceModel drives the pricing use cases over the in-memory adapters (catalogue events with replayed ids, item
// price commands, schedule and tax publication, quotes, the two clock-driven policies) and predicts every result,
// every refusal, the stored state and the CloudEvents that reach the wire (type, subject, count), decoded from the
// real Kafka encoder's bytes.
type serviceModel struct {
	cov    *modelCoverage
	store  *memory.Store
	clock  *memory.Clock
	deps   usecases.Deps
	enc    *kafka.Encoder
	seen   int // outbox events already compared
	claims map[string]bool
	cat    map[string]itemprice.CatalogState
	items  map[string]*svcItem
	quotes map[string]*svcQuote
	ids    map[string]bool // every server-minted id seen so far
	sched  int64           // current schedule version, 0 none
	tax    int64           // current tax table version, 0 none
	evN    int
}

func newServiceModel(cov *modelCoverage) *serviceModel {
	clock := memory.NewClock(t0)
	store := memory.NewStore(clock)
	return &serviceModel{
		cov: cov, store: store, clock: clock, enc: kafka.NewEncoder(),
		deps: usecases.Deps{
			ItemPrices: store.ItemPrices(), Schedules: store.Schedules(), TaxTables: store.TaxTables(), Quotes: store.Quotes(),
			Catalog: store.Catalog(), Inbox: store.Inbox(), Outbox: store.Outbox(), UoW: store.UnitOfWork(),
			Clock: clock, IDs: &memory.SequentialIDs{}, Currency: cur, QuoteTTL: svcQuoteTTL,
		},
		claims: map[string]bool{}, cat: map[string]itemprice.CatalogState{}, items: map[string]*svcItem{},
		quotes: map[string]*svcQuote{}, ids: map[string]bool{},
	}
}

func (m *serviceModel) now() time.Time { return m.clock.Now() }

// wire returns the CloudEvents the command published, as a consumer decodes them from the encoder's bytes.
func (m *serviceModel) wire(t *rapid.T) []svcWire {
	events := m.store.Events()
	fresh := events[m.seen:]
	m.seen = len(events)
	msgs, err := m.enc.Encode(fresh...)
	if err != nil {
		t.Fatalf("encode %d events: %v", len(fresh), err)
	}
	out := make([]svcWire, 0, len(msgs))
	for _, msg := range msgs {
		e, err := cloudevents.Decode(msg.Value)
		if err != nil {
			t.Fatalf("decode %s: %v", msg.Value, err)
		}
		out = append(out, svcWire{typ: e.Type(), subject: e.Subject()})
	}
	return out
}

// expectWire compares what reached the wire with the model (order-insensitive within one command: a policy pass may
// visit several items).
func (m *serviceModel) expectWire(t *rapid.T, what string, want []svcWire) []svcWire {
	got := m.wire(t)
	g, w := slices.Clone(got), slices.Clone(want)
	cmp := func(a, b svcWire) int { return strings.Compare(svcWireKey(a), svcWireKey(b)) }
	slices.SortFunc(g, cmp)
	slices.SortFunc(w, cmp)
	if !slices.Equal(g, w) {
		t.Fatalf("%s published %v, model predicts %v", what, got, want)
	}
	return got
}

// result checks a command's error against the model's prediction and records the outcome.
func (m *serviceModel) result(t *rapid.T, what string, err, want error) bool {
	switch {
	case want != nil && !errors.Is(err, want):
		t.Fatalf("%s: err = %v, want %v", what, err, want)
	case want == nil && err != nil:
		t.Fatalf("%s: unexpected %v", what, err)
	case want != nil:
		m.cov.ran("refused:" + what + ":" + want.Error())
		m.expectWire(t, what+" (refused)", nil)
		return false
	}
	m.cov.ran("ok:" + what)
	return true
}

// settle is the model of an accepted item command: version + 1, evaluated now, ItemPriceChanged iff the view moved.
func (m *serviceModel) settle(id string, it *svcItem) []svcWire {
	it.version++
	it.evaluated = m.now()
	eff, end := it.effective(m.now())
	// a new price starts from the zero view, so a free item (list 0) publishes nothing (Observation in PBT.md)
	if it.pubList == it.list && it.pubEff == eff && it.pubEnd.Equal(end) {
		return nil
	}
	it.pubList, it.pubEff, it.pubEnd = it.list, eff, end
	return []svcWire{{svcTypeChanged, id}}
}

func (m *serviceModel) catalogState(id string) itemprice.CatalogState {
	if st, ok := m.cat[id]; ok {
		return st
	}
	return itemprice.CatalogUnknown
}

func (m *serviceModel) drawItem(t *rapid.T) string {
	return rapid.SampledFrom(svcItems).Draw(t, "item")
}

// drawEventID draws a fresh CloudEvents id, or one already claimed (a redelivery).
func (m *serviceModel) drawEventID(t *rapid.T) string {
	if m.evN > 0 && rapid.IntRange(0, 3).Draw(t, "redelivery") == 0 {
		return fmt.Sprintf("evt-%d", rapid.IntRange(1, m.evN).Draw(t, "replayed"))
	}
	m.evN++
	return fmt.Sprintf("evt-%d", m.evN)
}

func (m *serviceModel) catalogEvent(t *rapid.T) {
	id, eventID := m.drawItem(t), m.drawEventID(t)
	if rapid.IntRange(0, 9).Draw(t, "invalidId") == 0 {
		id = ""
	}
	discontinue := rapid.IntRange(0, 3).Draw(t, "discontinue") == 0
	c := usecases.Consumer{Deps: m.deps}
	var err error
	if discontinue {
		err = c.CatalogItemDiscontinued(bg, eventID, "t", id)
	} else {
		err = c.CatalogItemCreated(bg, eventID, "t", id)
	}
	what := map[bool]string{false: "CatalogItemCreated", true: "CatalogItemDiscontinued"}[discontinue]
	if id == "" {
		m.result(t, what, err, usecases.ErrInvalidEvent)
		return
	}
	m.result(t, what, err, nil)
	if m.claims[eventID] {
		m.cov.ran("redelivered:" + what)
		m.expectWire(t, what+" (redelivered)", nil)
		return
	}
	m.claims[eventID] = true
	var want []svcWire
	switch it := m.items[id]; {
	case !discontinue:
		if _, ok := m.cat[id]; !ok {
			m.cat[id] = itemprice.CatalogActive
		}
	case it != nil && it.active: // WithdrawOnDiscontinue
		m.cat[id] = itemprice.CatalogDiscontinued
		it.active, it.version, it.evaluated = false, it.version+1, m.now()
		want = []svcWire{{svcTypeWithdrawn, id}}
		m.cov.ran("withdrawOnDiscontinue")
	default:
		m.cat[id] = itemprice.CatalogDiscontinued
	}
	m.expectWire(t, what, want)
}

func (m *serviceModel) drawList(t *rapid.T) int64 {
	return rapid.SampledFrom([]int64{-1, 0, 1, 100, 250, 1000, 20000}).Draw(t, "list")
}

func (m *serviceModel) create(t *rapid.T) {
	id, list := m.drawItem(t), m.drawList(t)
	v, err := (usecases.CreateItemPrice{Deps: m.deps}).Execute(bg, usecases.CreateItemPriceInput{CatalogItemID: id, ListPrice: brl(list)})
	var want error
	switch {
	case m.catalogState(id) != itemprice.CatalogActive:
		want = itemprice.ErrUnknownCatalogItem
	case list < 0:
		want = shared.ErrNegativeAmount
	case m.items[id] != nil:
		want = ports.ErrConcurrentUpdate
	}
	if !m.result(t, "CreateItemPrice", err, want) {
		return
	}
	it := &svcItem{active: true, list: list}
	m.items[id] = it
	m.expectWire(t, "CreateItemPrice", m.settle(id, it))
	if v.Version != 1 || v.ListPrice != brl(list) {
		t.Fatalf("CreateItemPrice view = %+v", v)
	}
}

// itemRefusal is the precedence every item command shares: unknown item, then a withdrawn price.
func (m *serviceModel) itemRefusal(id string) error {
	it := m.items[id]
	switch {
	case it == nil:
		return ports.ErrNotFound
	case !it.active:
		return shared.ErrIllegalTransition
	}
	return nil
}

func (m *serviceModel) setList(t *rapid.T) {
	id, list := m.drawItem(t), m.drawList(t)
	it := m.items[id]
	if it != nil && len(it.sales) > 0 && rapid.IntRange(0, 2).Draw(t, "onSalePrice") == 0 {
		list = rapid.SampledFrom(it.sales).Draw(t, "heldSale").price // equal to a held sale: the refusal's boundary
	}
	var expected int64
	if it != nil {
		expected = rapid.SampledFrom([]int64{0, it.version, it.version - 1}).Draw(t, "expectedVersion")
	}
	_, err := (usecases.SetListPrice{Deps: m.deps}).Execute(bg, usecases.SetListPriceInput{CatalogItemID: id, ListPrice: brl(list), ExpectedVersion: expected})
	want := m.setListRefusal(id, list, expected)
	if !m.result(t, "SetListPrice", err, want) {
		return
	}
	it.list = list
	m.expectWire(t, "SetListPrice", m.settle(id, it))
}

func (m *serviceModel) setListRefusal(id string, list, expected int64) error {
	it := m.items[id]
	switch {
	case it == nil:
		return ports.ErrNotFound
	case expected > 0 && expected != it.version:
		return ports.ErrConcurrentUpdate
	case !it.active:
		return shared.ErrIllegalTransition
	case m.catalogState(id) != itemprice.CatalogActive:
		return itemprice.ErrUnknownCatalogItem
	case list < 0:
		return shared.ErrNegativeAmount
	}
	for _, s := range it.sales {
		if s.price >= list {
			return itemprice.ErrSaleNotBelowList
		}
	}
	return nil
}

// liveSales are the held windows that have not ended.
func (it *svcItem) liveSales(now time.Time) []svcSale {
	var live []svcSale
	for _, s := range it.sales {
		if s.to.After(now) {
			live = append(live, s)
		}
	}
	return live
}

func (m *serviceModel) scheduleSale(t *rapid.T) {
	id := m.drawItem(t)
	it := m.items[id]
	price := int64(0)
	if it != nil {
		price = rapid.SampledFrom([]int64{0, it.list / 2, it.list - 1, it.list}).Draw(t, "salePrice")
	}
	from := m.now().Add(time.Duration(rapid.IntRange(-1, 3).Draw(t, "fromHalfHours")) * 30 * time.Minute)
	to := from.Add(time.Hour)
	v, err := (usecases.ScheduleSale{Deps: m.deps}).Execute(bg, usecases.ScheduleSaleInput{CatalogItemID: id, Price: brl(price), From: from, To: to})
	want := m.itemRefusal(id)
	switch {
	case want != nil:
	case m.catalogState(id) != itemprice.CatalogActive:
		want = itemprice.ErrUnknownCatalogItem
	case price < 0:
		want = shared.ErrNegativeAmount
	case price >= it.list:
		want = itemprice.ErrSaleNotBelowList
	default:
		for _, o := range it.liveSales(m.now()) {
			if from.Before(o.to) && o.from.Before(to) {
				want = itemprice.ErrOverlappingSaleWindow
			}
		}
	}
	if !m.result(t, "ScheduleSale", err, want) {
		return
	}
	if m.ids["sale:"+v.SaleID] || v.Price != brl(price) || !v.From.Equal(from) || !v.To.Equal(to) {
		t.Fatalf("ScheduleSale returned %+v (a sale id is fresh)", v)
	}
	m.ids["sale:"+v.SaleID] = true
	it.sales = append(it.liveSales(m.now()), svcSale{id: v.SaleID, price: price, from: from, to: to})
	m.expectWire(t, "ScheduleSale", m.settle(id, it))
}

func (m *serviceModel) cancelSale(t *rapid.T) {
	id := m.drawItem(t)
	saleIDs := []string{"sale-unknown"}
	if it := m.items[id]; it != nil {
		for _, s := range it.sales {
			saleIDs = append(saleIDs, s.id)
		}
	}
	saleID := rapid.SampledFrom(saleIDs).Draw(t, "saleId")
	_, err := (usecases.CancelSale{Deps: m.deps}).Execute(bg, id, saleID)
	want := m.itemRefusal(id)
	if want == nil && saleID == "sale-unknown" {
		want = itemprice.ErrUnknownSale
	}
	if !m.result(t, "CancelSale", err, want) {
		return
	}
	it := m.items[id]
	it.sales = slices.DeleteFunc(it.sales, func(s svcSale) bool { return s.id == saleID })
	m.expectWire(t, "CancelSale", m.settle(id, it))
}

func (m *serviceModel) withdraw(t *rapid.T) {
	if rapid.IntRange(0, 3).Draw(t, "rare") != 0 {
		return
	}
	id := m.drawItem(t)
	_, err := (usecases.WithdrawPrice{Deps: m.deps}).Execute(bg, id)
	if !m.result(t, "WithdrawPrice", err, m.itemRefusal(id)) {
		return
	}
	it := m.items[id]
	it.active, it.version, it.evaluated = false, it.version+1, m.now()
	m.expectWire(t, "WithdrawPrice", []svcWire{{svcTypeWithdrawn, id}})
}

// drawVersion draws the next version, a stale one or an out-of-range one.
func drawVersion(t *rapid.T, cur int64, label string) int64 {
	return rapid.OneOf(rapid.Just(cur+1), rapid.Just(cur+1), rapid.Just(cur+2), rapid.Just(cur), rapid.Just(int64(0))).Draw(t, label)
}

func versionRefusal(version, cur int64, stale error) error {
	switch {
	case version < 1:
		return shared.ErrValidation
	case version <= cur:
		return stale
	}
	return nil
}

func (m *serviceModel) publishSchedule(t *rapid.T) {
	version := drawVersion(t, m.sched, "scheduleVersion")
	v, err := (usecases.PublishChargeSchedule{Deps: m.deps}).Execute(bg, usecases.PublishChargeScheduleInput{Version: version, Tiers: fullTiers()})
	if !m.result(t, "PublishChargeSchedule", err, versionRefusal(version, m.sched, schedule.ErrNonIncreasingVersion)) {
		return
	}
	m.fresh(t, "schedule:"+v.ScheduleID)
	m.sched = version
	m.expectWire(t, "PublishChargeSchedule", []svcWire{{svcTypeSchedule, v.ScheduleID}})
}

func (m *serviceModel) publishTax(t *rapid.T) {
	version := drawVersion(t, m.tax, "taxVersion")
	v, err := (usecases.PublishTaxTable{Deps: m.deps}).Execute(bg, usecases.PublishTaxTableInput{Version: version, Bands: bands()})
	if !m.result(t, "PublishTaxTable", err, versionRefusal(version, m.tax, tax.ErrNonIncreasingVersion)) {
		return
	}
	m.fresh(t, "tax:"+v.TaxTableID)
	m.tax = version
	m.expectWire(t, "PublishTaxTable", []svcWire{{svcTypeTax, v.TaxTableID}})
}

// fresh asserts a server-minted id was never returned before (ids are minted before validation, so the model does not
// predict them as a counter).
func (m *serviceModel) fresh(t *rapid.T, key string) {
	if key == "" || strings.HasSuffix(key, ":") || m.ids[key] {
		t.Fatalf("server-minted id %q is empty or reused", key)
	}
	m.ids[key] = true
}

// svcRates is the model's copy of bands(): 000-499 at 10%, 500-999 at 2.5%, letters untaxed.
func svcRate(prefix string) int64 {
	switch {
	case prefix >= "000" && prefix <= "499":
		return 1000
	case prefix >= "500" && prefix <= "999":
		return 250
	}
	return 0
}

// svcTotal is the model's binding total of one line in one STANDARD group (500, free from 15000 of goods).
func svcTotal(unit int64, qty int, prefix string) int64 {
	goods := unit * int64(qty)
	delivery := int64(500)
	if goods >= 15000 {
		delivery = 0
	}
	base := goods + delivery
	taxMinor := base * svcRate(prefix) / 10000
	if 2*(base*svcRate(prefix)%10000) >= 10000 {
		taxMinor++
	}
	return base + taxMinor
}

func (m *serviceModel) issueQuote(t *rapid.T) {
	id, qty := m.drawItem(t), rapid.SampledFrom([]int{1, 3, 1000}).Draw(t, "qty")
	prefix := rapid.SampledFrom([]string{"100", "499", "500", "A00"}).Draw(t, "prefix")
	v, err := (usecases.IssuePriceQuote{Deps: m.deps}).Execute(bg, usecases.IssuePriceQuoteInput{
		CartID: "cart-1", DestinationPostalPrefix: prefix, Lines: []usecases.QuoteLine{{CatalogItemID: id, Quantity: qty}},
		Groups: []usecases.QuoteGroup{{GroupNo: 1, OfferID: "off-1", Tier: shared.TierStandard, LineNos: []int{1}}},
	})
	it := m.items[id]
	var want error
	switch {
	case m.sched == 0:
		want = quote.ErrNoChargeSchedule
	case m.tax == 0:
		want = quote.ErrNoTaxTable
	case it == nil || !it.active:
		want = quote.ErrItemNotPriced
	}
	if !m.result(t, "IssuePriceQuote", err, want) {
		return
	}
	unit, _ := it.effective(m.now())
	if total := svcTotal(unit, qty, prefix); v.TotalMinor != total || !v.ExpiresAt.Equal(m.now().Add(svcQuoteTTL)) {
		t.Fatalf("quote %+v: want total %d expiring %v", v, total, m.now().Add(svcQuoteTTL))
	}
	m.fresh(t, "quote:"+v.QuoteID)
	m.quotes[v.QuoteID] = &svcQuote{expiresAt: m.now().Add(svcQuoteTTL)}
	m.expectWire(t, "IssuePriceQuote", []svcWire{{svcTypeQuote, v.QuoteID}})
}

func (m *serviceModel) expireQuotes(t *rapid.T) {
	n, err := (usecases.ExpireQuotes{Deps: m.deps}).Execute(bg)
	want := 0
	for _, q := range m.quotes {
		if !q.expired && !q.expiresAt.After(m.now()) {
			q.expired = true
			want++
		}
	}
	m.result(t, "ExpireQuotes", err, nil)
	if n != want {
		t.Fatalf("ExpireQuotes expired %d, model %d", n, want)
	}
	if want > 0 {
		m.cov.ran("expired")
	}
	m.expectWire(t, "ExpireQuotes (no event, model-gap decision 3)", nil)
}

// nextBoundary is the model's earliest window start or end after the last evaluation; zero for a withdrawn price.
func (it *svcItem) nextBoundary() time.Time {
	var next time.Time
	if !it.active {
		return next
	}
	for _, s := range it.sales {
		for _, at := range []time.Time{s.from, s.to} {
			if at.After(it.evaluated) && (next.IsZero() || at.Before(next)) {
				next = at
			}
		}
	}
	return next
}

func (m *serviceModel) publishBoundaries(t *rapid.T) {
	n, err := (usecases.PublishBoundaries{Deps: m.deps}).Execute(bg)
	m.result(t, "PublishBoundaries", err, nil)
	var want []svcWire
	due := 0
	for _, id := range svcItems {
		it := m.items[id]
		if it == nil {
			continue
		}
		if b := it.nextBoundary(); !b.IsZero() && !b.After(m.now()) {
			due++
			want = append(want, m.settle(id, it)...)
		}
	}
	if n != due {
		t.Fatalf("PublishBoundaries handled %d, model %d due", n, due)
	}
	if len(want) > 0 {
		m.cov.ran("boundaryEvent")
	}
	m.expectWire(t, "PublishBoundaries", want)
}

// advance moves the clock by whole half hours (onto window boundaries) or by a few minutes, or onto a quote's expiry.
func (m *serviceModel) advance(t *rapid.T) {
	if rapid.Bool().Draw(t, "halfHours") {
		m.clock.Advance(time.Duration(rapid.IntRange(0, 2).Draw(t, "steps")) * 30 * time.Minute)
		return
	}
	m.clock.Advance(time.Duration(rapid.IntRange(1, 16).Draw(t, "minutes")) * time.Minute)
}

// check is the invariant: the stored item prices, the catalogue view and the outbox agree with the model, and the
// effective price never exceeds the list price.
func (m *serviceModel) check(t *rapid.T) {
	for _, id := range svcItems {
		if st, err := m.deps.Catalog.State(bg, itemprice.ID(id)); err != nil || st != m.catalogState(id) {
			t.Fatalf("catalogue view of %s = %s %v, model %s", id, st, err, m.catalogState(id))
		}
		p, err := m.deps.ItemPrices.Get(bg, itemprice.ID(id))
		it := m.items[id]
		if it == nil {
			if !errors.Is(err, ports.ErrNotFound) {
				t.Fatalf("item %s: Get = %v, model holds none", id, err)
			}
			continue
		}
		eff, _ := it.effective(m.now())
		state := map[bool]itemprice.State{true: itemprice.StateActive, false: itemprice.StateWithdrawn}[it.active]
		if err != nil || p.State() != state || p.ListPrice() != brl(it.list) || p.Version() != it.version ||
			p.EffectivePrice(m.now()) != brl(eff) || len(p.Sales()) != len(it.sales) {
			t.Fatalf("item %s stored as %+v (err %v), model %+v", id, p.Snapshot(), err, *it)
		}
	}
	if got := m.store.Counts().OutboxEvents; got != m.seen {
		t.Fatalf("outbox holds %d events, %d were accounted for", got, m.seen)
	}
}

func (m *serviceModel) state() string {
	quoted, expired := 0, 0
	for _, q := range m.quotes {
		quoted++
		if q.expired {
			expired++
		}
	}
	it := m.items["sku-1"]
	switch {
	case expired > 0:
		return "QUOTE_EXPIRED"
	case quoted > 0:
		return "QUOTED"
	case it == nil:
		return "UNPRICED"
	case !it.active:
		return "WITHDRAWN"
	}
	if eff, _ := it.effective(m.now()); eff < it.list {
		return "ON_SALE"
	}
	return "AT_LIST"
}

// warmUp catalogues both items and, in most runs, publishes a schedule and a tax table and prices sku-1, all through
// the checked commands, so deep states (quotes, sales, boundaries) are reached at the default 100 checks.
func (m *serviceModel) warmUp(t *rapid.T) {
	for range 2 {
		m.catalogEvent(t)
	}
	if rapid.IntRange(0, 3).Draw(t, "cold") == 0 {
		return
	}
	for _, step := range []func(*rapid.T){m.publishSchedule, m.publishTax, m.create, m.scheduleSale} {
		step(t)
	}
}

func runServiceModel(t *testing.T, cov *modelCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		m := newServiceModel(cov)
		m.warmUp(t)
		m.check(t)
		cov.repeat(t, map[string]func(*rapid.T){
			"catalogEvent": m.catalogEvent, "create": m.create, "setList": m.setList, "scheduleSale": m.scheduleSale,
			"cancelSale": m.cancelSale, "withdraw": m.withdraw, "publishSchedule": m.publishSchedule, "publishTax": m.publishTax,
			"issueQuote": m.issueQuote, "expireQuotes": m.expireQuotes, "publishBoundaries": m.publishBoundaries, "advance": m.advance,
		}, m.check, m.state)
	})
}

// TestPricingServiceModelProp is the application-layer model-based test: the use cases over the in-memory adapters.
func TestPricingServiceModelProp(t *testing.T) { runServiceModel(t, nil) }

// TestPricingServiceModelPropCoverage: at rapid's default 100 checks every use case is accepted and refused for each
// documented reason, a redelivered event changes nothing, both policies publish, and the deep states are reached.
// Four rapid.Check runs share one counter (about 40 required outcomes; a single run misses one now and then).
func TestPricingServiceModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	for range 4 {
		runServiceModel(t, cov)
	}
	cov.require(t, []string{
		"ok:CatalogItemCreated", "ok:CatalogItemDiscontinued", "redelivered:CatalogItemCreated", "redelivered:CatalogItemDiscontinued",
		"refused:CatalogItemCreated:" + usecases.ErrInvalidEvent.Error(), "withdrawOnDiscontinue",
		"ok:CreateItemPrice", "refused:CreateItemPrice:" + itemprice.ErrUnknownCatalogItem.Error(),
		"refused:CreateItemPrice:" + shared.ErrNegativeAmount.Error(), "refused:CreateItemPrice:" + ports.ErrConcurrentUpdate.Error(),
		"ok:SetListPrice", "refused:SetListPrice:" + ports.ErrNotFound.Error(), "refused:SetListPrice:" + ports.ErrConcurrentUpdate.Error(),
		"refused:SetListPrice:" + shared.ErrIllegalTransition.Error(), "refused:SetListPrice:" + itemprice.ErrSaleNotBelowList.Error(),
		"refused:SetListPrice:" + shared.ErrNegativeAmount.Error(),
		"ok:ScheduleSale", "refused:ScheduleSale:" + itemprice.ErrSaleNotBelowList.Error(),
		"refused:ScheduleSale:" + itemprice.ErrOverlappingSaleWindow.Error(), "refused:ScheduleSale:" + ports.ErrNotFound.Error(),
		"ok:CancelSale", "refused:CancelSale:" + itemprice.ErrUnknownSale.Error(),
		"ok:WithdrawPrice", "refused:WithdrawPrice:" + shared.ErrIllegalTransition.Error(),
		"ok:PublishChargeSchedule", "refused:PublishChargeSchedule:" + schedule.ErrNonIncreasingVersion.Error(),
		"refused:PublishChargeSchedule:" + shared.ErrValidation.Error(),
		"ok:PublishTaxTable", "refused:PublishTaxTable:" + tax.ErrNonIncreasingVersion.Error(),
		"ok:IssuePriceQuote", "refused:IssuePriceQuote:" + quote.ErrNoChargeSchedule.Error(),
		"refused:IssuePriceQuote:" + quote.ErrNoTaxTable.Error(), "refused:IssuePriceQuote:" + quote.ErrItemNotPriced.Error(),
		"expired", "boundaryEvent",
	}, []string{"UNPRICED", "AT_LIST", "ON_SALE", "WITHDRAWN", "QUOTED", "QUOTE_EXPIRED"})
}
