package http_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pgregory.net/rapid"

	httpadapter "github.com/IQVO/pricing/internal/adapters/inbound/http"
	"github.com/IQVO/pricing/internal/adapters/kafka/cloudevents"
	"github.com/IQVO/pricing/internal/adapters/outbound/kafka"
	"github.com/IQVO/pricing/internal/adapters/outbound/memory"
	"github.com/IQVO/pricing/internal/application/usecases"
)

// imAnswer is one answer the model expects from a fresh run of a keyed POST: status, problem slug ("" for a 2xx),
// whether ADR 0011 stores it under the key (2xx, FINAL, OUTCOME) and the CloudEvents types it publishes.
type imAnswer struct {
	status int
	slug   string
	stored bool
	types  []string
}

// imRecord is what the model remembers under a key: the request it answered and the exact bytes it answered with.
type imRecord struct {
	request string
	status  int
	body    string
}

// idemModel drives the real router (Idempotency-Key middleware, handlers, use cases, in-memory store and
// idempotency store) with keyed POSTs drawn from a small key pool, and predicts every answer: a stored answer under
// the same key and request is replayed byte for byte with Idempotency-Replayed: true and publishes nothing; the same
// key with another request is 409 idempotency-key-reused; a RETRYABLE refusal is not stored, so the same key runs
// the request again (and succeeds once the catalogue knows the item); a missing key is 400.
type idemModel struct {
	cov     *modelCoverage
	router  http.Handler
	store   *memory.Store
	deps    usecases.Deps
	enc     *kafka.Encoder
	seen    int
	keys    map[string]imRecord
	catalog map[string]bool // ACTIVE in the catalogue view
	priced  map[string]bool
	taxV    int64
	evN     int
	retry   func(t *rapid.T) // re-sends the previous keyed request exactly (a client retry)
}

func newIdemModel(cov *modelCoverage) *idemModel {
	clock := memory.NewClock(t0)
	s := memory.NewStore(clock)
	deps := usecases.Deps{
		ItemPrices: s.ItemPrices(), Schedules: s.Schedules(), TaxTables: s.TaxTables(), Quotes: s.Quotes(),
		Catalog: s.Catalog(), Inbox: s.Inbox(), Outbox: s.Outbox(), UoW: s.UnitOfWork(),
		Clock: clock, IDs: &memory.SequentialIDs{}, Currency: "BRL",
	}
	api := &httpadapter.Server{
		CreateItemPrice: usecases.CreateItemPrice{Deps: deps}, PublishTaxTable: usecases.PublishTaxTable{Deps: deps},
		GetItemPrice: usecases.GetItemPrice{Deps: deps}, GetTaxTable: usecases.GetCurrentTaxTable{Deps: deps},
		IdempotencyStore: s.Idempotency(), Clock: clock, Readiness: httpadapter.NewReadiness(0, 0),
	}
	return &idemModel{
		cov: cov, router: httpadapter.NewRouter(api, slog.New(slog.DiscardHandler), ""), store: s, deps: deps,
		enc: kafka.NewEncoder(), keys: map[string]imRecord{}, catalog: map[string]bool{}, priced: map[string]bool{},
	}
}

// published returns the CloudEvents types the last request appended to the outbox, decoded from the encoder's bytes.
func (m *idemModel) published(t *rapid.T) []string {
	events := m.store.Events()
	fresh := events[m.seen:]
	m.seen = len(events)
	msgs, err := m.enc.Encode(fresh...)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, msg := range msgs {
		e, err := cloudevents.Decode(msg.Value)
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, e.Type())
	}
	return types
}

func (m *idemModel) post(path, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, strings.NewReader(body))
	if key != "" {
		req.Header.Set(httpadapter.IdempotencyKeyHeader, key)
	}
	rec := httptest.NewRecorder()
	m.router.ServeHTTP(rec, req)
	return rec
}

func imSlug(t *rapid.T, body string) string {
	var p struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatalf("problem body %q: %v", body, err)
	}
	return strings.TrimPrefix(p.Type, "/problems/")
}

// drawKey draws a key from a small pool, so keys are reused across requests and routes.
func drawKey(t *rapid.T) string {
	return rapid.SampledFrom([]string{"k-1", "k-2", "k-3", "k-4", "k-5", ""}).Draw(t, "key")
}

const (
	imTypeChanged = "com.retailnetwork.storefront.pricing.itemprice.ItemPriceChanged"
	imTypeTax     = "com.retailnetwork.storefront.pricing.taxtable.TaxTableChanged"
)

// createItem is POST /item-prices for one of two items, at a positive, zero or negative list price.
func (m *idemModel) createItem(t *rapid.T) {
	item := rapid.SampledFrom([]string{"sku-1", "sku-2"}).Draw(t, "item")
	list := rapid.SampledFrom([]int64{100, 0, -1}).Draw(t, "list")
	key := drawKey(t)
	m.retry = func(t *rapid.T) { m.createItemWith(t, item, list, key) }
	m.createItemWith(t, item, list, key)
}

func (m *idemModel) createItemWith(t *rapid.T, item string, list int64, key string) {
	body := fmt.Sprintf(`{"catalogItemId":%q,"listPrice":{"amountMinor":%d,"currency":"BRL"}}`, item, list)
	var want imAnswer
	switch {
	case !m.catalog[item]:
		want = imAnswer{status: http.StatusUnprocessableEntity, slug: "unknown-catalog-item"}
	case list < 0:
		want = imAnswer{status: http.StatusUnprocessableEntity, slug: "negative-amount", stored: true}
	case m.priced[item]:
		want = imAnswer{status: http.StatusConflict, slug: "concurrent-update"}
	default:
		want = imAnswer{status: http.StatusCreated, stored: true}
		if list > 0 {
			want.types = []string{imTypeChanged}
		}
	}
	if m.request(t, key, "/item-prices", body, want) && want.status == http.StatusCreated {
		m.priced[item] = true
	}
}

// publishTax is POST /tax-tables with the next, a stale or an out-of-range version, and valid or out-of-range rates.
func (m *idemModel) publishTax(t *rapid.T) {
	version := rapid.SampledFrom([]int64{m.taxV + 1, m.taxV + 1, m.taxV, 0}).Draw(t, "version")
	rate := rapid.SampledFrom([]int{1000, 1000, 10001}).Draw(t, "rate")
	key := drawKey(t)
	m.retry = func(t *rapid.T) { m.publishTaxWith(t, version, rate, key) }
	m.publishTaxWith(t, version, rate, key)
}

func (m *idemModel) publishTaxWith(t *rapid.T, version int64, rate int, key string) {
	body := fmt.Sprintf(`{"version":%d,"bands":[{"postalPrefixFrom":"000","postalPrefixTo":"999","rateBasisPoints":%d}]}`, version, rate)
	var want imAnswer
	switch {
	case version < 1:
		want = imAnswer{status: http.StatusUnprocessableEntity, slug: "validation-failed"}
	case rate > 10000:
		want = imAnswer{status: http.StatusUnprocessableEntity, slug: "rate-out-of-range", stored: true}
	case version <= m.taxV:
		want = imAnswer{status: http.StatusConflict, slug: "non-increasing-version", stored: true}
	default:
		want = imAnswer{status: http.StatusCreated, stored: true, types: []string{imTypeTax}}
	}
	if m.request(t, key, "/tax-tables", body, want) && want.status == http.StatusCreated {
		m.taxV = version
	}
}

// request sends one keyed POST and checks it against the model; it reports whether the request ran fresh (so the
// caller applies its state change).
func (m *idemModel) request(t *rapid.T, key, path, body string, fresh imAnswer) bool {
	rec := m.post(path, key, body)
	got, replayed := rec.Body.String(), rec.Header().Get(httpadapter.ReplayedHeader)
	request := path + "\n" + body
	stored, known := m.keys[key]
	switch {
	case key == "":
		m.expect(t, rec, http.StatusBadRequest, "idempotency-key-required", "", nil)
		return false
	case known && stored.request != request:
		m.expect(t, rec, http.StatusConflict, "idempotency-key-reused", "", nil)
		return false
	case known:
		if rec.Code != stored.status || got != stored.body || replayed != "true" {
			t.Fatalf("replay of %s under %s: %d %q (replayed %q), want the stored %d %q", path, key, rec.Code, got, replayed, stored.status, stored.body)
		}
		m.expectTypes(t, "replay", nil)
		m.cov.ran(fmt.Sprintf("replayed:%d", stored.status))
		return false
	}
	m.expect(t, rec, fresh.status, fresh.slug, replayed, fresh.types)
	if fresh.stored {
		m.keys[key] = imRecord{request: request, status: rec.Code, body: got}
	}
	m.cov.ran(fmt.Sprintf("fresh:%d:%s:stored=%t", fresh.status, fresh.slug, fresh.stored))
	return true
}

func (m *idemModel) expect(t *rapid.T, rec *httptest.ResponseRecorder, status int, slug, replayed string, types []string) {
	if rec.Code != status || replayed != "" {
		t.Fatalf("status %d (replayed %q), want %d: %s", rec.Code, replayed, status, rec.Body.String())
	}
	if slug != "" {
		if got := imSlug(t, rec.Body.String()); got != slug {
			t.Fatalf("problem %q, want %q: %s", got, slug, rec.Body.String())
		}
		m.cov.ran("problem:" + slug)
	}
	m.expectTypes(t, fmt.Sprintf("%d %s", status, slug), types)
}

func (m *idemModel) expectTypes(t *rapid.T, what string, want []string) {
	if got := m.published(t); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%s published %v, want %v", what, got, want)
	}
}

// retryLast re-sends the previous keyed request with the same key and body, as a client does after a lost answer.
func (m *idemModel) retryLast(t *rapid.T) {
	if m.retry != nil {
		m.retry(t)
	}
}

// catalogued feeds CatalogItemCreated, so an item a RETRYABLE answer refused can be created by the same key later.
func (m *idemModel) catalogued(t *rapid.T) {
	item := rapid.SampledFrom([]string{"sku-1", "sku-2"}).Draw(t, "item")
	m.evN++
	if err := (usecases.Consumer{Deps: m.deps}).CatalogItemCreated(context.Background(), fmt.Sprintf("evt-%d", m.evN), "t", item); err != nil {
		t.Fatal(err)
	}
	m.catalog[item] = true
	m.expectTypes(t, "CatalogItemCreated", nil)
}

// check is the invariant: the stored item prices and the current tax version are what the model holds.
func (m *idemModel) check(t *rapid.T) {
	for _, item := range []string{"sku-1", "sku-2"} {
		_, err := (usecases.GetItemPrice{Deps: m.deps}).Execute(context.Background(), item)
		if (err == nil) != m.priced[item] {
			t.Fatalf("item %s: Get err = %v, model priced = %v", item, err, m.priced[item])
		}
	}
	cur, err := m.deps.TaxTables.Current(context.Background())
	if (m.taxV == 0) != (err != nil) || (err == nil && cur.Version() != m.taxV) {
		t.Fatalf("current tax table = %v %v, model version %d", cur, err, m.taxV)
	}
}

func (m *idemModel) state() string {
	switch n := len(m.keys); {
	case n == 0:
		return "NO_KEY_STORED"
	case n < 3:
		return "SOME_KEYS_STORED"
	default:
		return "MANY_KEYS_STORED"
	}
}

func runIdempotencyModel(t *testing.T, cov *modelCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		m := newIdemModel(cov)
		cov.repeat(t, map[string]func(*rapid.T){
			"createItem": m.createItem, "publishTax": m.publishTax, "catalogued": m.catalogued, "retry": m.retryLast,
		}, m.check, m.state)
	})
}

// TestIdempotencyKeyReplayModelProp is the model-based test of the Idempotency-Key contract (ADR 0008, ADR 0011) over
// the real router and the in-memory adapters.
func TestIdempotencyKeyReplayModelProp(t *testing.T) { runIdempotencyModel(t, nil) }

// TestIdempotencyKeyReplayModelPropCoverage: at rapid's default 100 checks (three runs pooled) every route answers fresh with every
// documented outcome, stored answers of each status are replayed, a reused key is refused and a missing key too.
func TestIdempotencyKeyReplayModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	for range 3 { // three rapid.Check runs share one counter: a replayed 409 needs a fresh stale version, then a retry
		runIdempotencyModel(t, cov)
	}
	cov.require(t, []string{
		"fresh:201::stored=true", "fresh:422:unknown-catalog-item:stored=false", "fresh:422:negative-amount:stored=true",
		"fresh:409:concurrent-update:stored=false", "fresh:422:validation-failed:stored=false",
		"fresh:422:rate-out-of-range:stored=true", "fresh:409:non-increasing-version:stored=true",
		"replayed:201", "replayed:422", "replayed:409", "problem:idempotency-key-reused", "problem:idempotency-key-required",
	}, []string{"NO_KEY_STORED", "SOME_KEYS_STORED", "MANY_KEYS_STORED"})
}
