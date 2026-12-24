package tax_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/pricing/internal/domain/shared"
	"github.com/IQVO/pricing/internal/domain/tax"
)

// tmTable is what the model knows about one published table. Its bands are kept as the model sorted them.
type tmTable struct {
	t           *tax.TaxTable
	id          tax.ID
	version     int64
	bands       []tax.TaxBand
	superseded  bool
	publishedAt time.Time
}

// taxModel drives the publication chain the way the use case does (Publish against the version of the CURRENT table,
// then Supersede the previous one), plus direct Supersede commands on any table and RateFor lookups. It predicts
// every refusal in the order the rules apply (id, version range, bands, stale version), the TaxTableChanged of every
// accepted publication, and that a superseded table can never be superseded again.
type taxModel struct {
	cov    *modelCoverage
	now    time.Time
	tables []*tmTable
	seq    int
}

// current is the model's CURRENT table, nil when none.
func (m *taxModel) current() *tmTable {
	for _, tt := range m.tables {
		if !tt.superseded {
			return tt
		}
	}
	return nil
}

func (m *taxModel) currentVersion() int64 {
	if c := m.current(); c != nil {
		return c.version
	}
	return 0
}

// tmPool is the band pool valid drafts draw from: disjoint, touching, a single-prefix band and the alphabet's ends.
var tmPool = []tax.TaxBand{
	{PostalPrefixFrom: "000", PostalPrefixTo: "099", RateBasisPoints: 0},
	{PostalPrefixFrom: "100", PostalPrefixTo: "100", RateBasisPoints: 1},
	{PostalPrefixFrom: "101", PostalPrefixTo: "4ZZ", RateBasisPoints: 1000},
	{PostalPrefixFrom: "700", PostalPrefixTo: "899", RateBasisPoints: 250},
	{PostalPrefixFrom: "A00", PostalPrefixTo: "ZZZ", RateBasisPoints: tax.MaxRateBasisPoints},
}

// tmPrefixes are the lookup prefixes: every band end, the gaps between bands, and the extremes.
var tmPrefixes = []string{"000", "099", "100", "101", "4ZZ", "500", "699", "700", "899", "900", "9ZZ", "A00", "ZZZ"}

// tmBandFaults are the faults injected into an otherwise valid band list, with the refusal each one must get.
var tmBandFaults = map[string]error{
	"empty": shared.ErrValidation, "badPrefix": shared.ErrValidation, "shortPrefix": shared.ErrValidation,
	"reversed": shared.ErrValidation, "rateLow": tax.ErrRateOutOfRange, "rateHigh": tax.ErrRateOutOfRange,
	"overlap": tax.ErrOverlappingTaxBand, "touchingEnds": tax.ErrOverlappingTaxBand,
}

func tmFaultNames() []string {
	names := make([]string, 0, len(tmBandFaults))
	for n := range tmBandFaults {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// drawBands draws a valid band list (a random non-empty subset of the pool, shuffled) and, in some draws, one fault.
func drawBands(t *rapid.T) ([]tax.TaxBand, string) {
	picked := rapid.SliceOfNDistinct(rapid.IntRange(0, len(tmPool)-1), 1, len(tmPool), rapid.ID[int]).Draw(t, "bands")
	bands := make([]tax.TaxBand, len(picked))
	for i, p := range picked {
		bands[i] = tmPool[p]
	}
	fault := ""
	if rapid.IntRange(0, 2).Draw(t, "faulty") == 0 {
		fault = rapid.SampledFrom(tmFaultNames()).Draw(t, "fault")
	}
	i := rapid.IntRange(0, len(bands)-1).Draw(t, "faultAt")
	switch fault {
	case "empty":
		bands = nil
	case "badPrefix":
		bands[i].PostalPrefixTo = "ab1"
	case "shortPrefix":
		bands[i].PostalPrefixFrom = "00"
	case "reversed":
		bands[i] = tax.TaxBand{PostalPrefixFrom: "Z00", PostalPrefixTo: "A00", RateBasisPoints: 5}
	case "rateLow":
		bands[i].RateBasisPoints = -1
	case "rateHigh":
		bands[i].RateBasisPoints = tax.MaxRateBasisPoints + 1
	case "overlap": // a band nested inside another one
		bands = append(bands, tax.TaxBand{PostalPrefixFrom: bands[i].PostalPrefixTo, PostalPrefixTo: bands[i].PostalPrefixTo, RateBasisPoints: 7})
	case "touchingEnds": // inclusive ends: sharing one prefix is an overlap
		bands = append(bands, tax.TaxBand{PostalPrefixFrom: bands[i].PostalPrefixTo, PostalPrefixTo: "ZZZ", RateBasisPoints: 7})
	}
	return bands, fault
}

// drawVersion draws a version around the current one: the next ones, the same (stale), a lower one, and the range ends.
func (m *taxModel) drawVersion(t *rapid.T) int64 {
	cur := m.currentVersion()
	return rapid.OneOf(
		rapid.Int64Range(cur+1, cur+3), rapid.Int64Range(cur+1, cur+3),
		rapid.Just(cur), rapid.Just(cur-1), rapid.SampledFrom([]int64{0, shared.MaxInt32, shared.MaxInt32 + 1}),
	).Draw(t, "version")
}

// predict lists the refusals the model expects, in the order the rules apply; empty means accepted.
func (m *taxModel) predict(id tax.ID, version int64, fault string) (string, error) {
	switch {
	case id == "":
		return "badId", shared.ErrValidation
	case version < 1 || version > shared.MaxInt32:
		return "versionRange", shared.ErrValidation
	case fault != "":
		return fault, tmBandFaults[fault]
	case version <= m.currentVersion():
		return "stale", tax.ErrNonIncreasingVersion
	}
	return "", nil
}

func (m *taxModel) publish(t *rapid.T) {
	m.seq++
	id := tax.ID(fmt.Sprintf("tax-%d", m.seq))
	if rapid.IntRange(0, 9).Draw(t, "badId") == 0 {
		id = ""
	}
	version := m.drawVersion(t)
	bands, fault := drawBands(t)
	label, wantErr := m.predict(id, version, fault)
	tt, events, err := tax.Publish(id, version, bands, m.currentVersion(), m.now)
	if wantErr != nil {
		if !errors.Is(err, wantErr) || tt != nil || events != nil {
			t.Fatalf("Publish(%q, v%d, %s) = %v, %v, %v; want %v", id, version, label, tt, events, err, wantErr)
		}
		m.cov.ran("refused:" + label)
		return
	}
	if err != nil {
		t.Fatalf("Publish(%q, v%d, %+v): %v", id, version, bands, err)
	}
	sorted := slices.Clone(bands)
	slices.SortFunc(sorted, func(a, b tax.TaxBand) int { return compareText(a.PostalPrefixFrom, b.PostalPrefixFrom) })
	want := []shared.Event{tax.TaxTableChanged{Header: shared.Header{Version: version, At: m.now}, TaxTableID: id, Bands: sorted}}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("Publish raised %+v, want %+v", events, want)
	}
	if prev := m.current(); prev != nil { // the use case supersedes the previous CURRENT table in the same unit of work
		if err := prev.t.Supersede(); err != nil {
			t.Fatalf("Supersede of the previous CURRENT table: %v", err)
		}
		prev.superseded = true
		m.cov.ran("ok:chain")
	}
	m.tables = append([]*tmTable{{t: tt, id: id, version: version, bands: sorted, publishedAt: m.now}}, m.tables...)
	m.cov.ran("ok:Publish")
}

func compareText(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// supersede is a direct Supersede on any table: legal once, then an illegal transition that changes nothing.
func (m *taxModel) supersede(t *rapid.T) {
	if len(m.tables) == 0 || rapid.IntRange(0, 3).Draw(t, "rare") != 0 {
		return
	}
	tt := rapid.SampledFrom(m.tables).Draw(t, "table")
	err := tt.t.Supersede()
	if tt.superseded {
		if !errors.Is(err, shared.ErrIllegalTransition) {
			t.Fatalf("Supersede of a SUPERSEDED table: %v, want ErrIllegalTransition", err)
		}
		m.cov.ran("refused:superseded")
		return
	}
	if err != nil {
		t.Fatalf("Supersede of the CURRENT table: %v", err)
	}
	tt.superseded = true
	m.cov.ran("ok:Supersede")
}

// tmRate is the model's lookup: a linear scan of the model's bands.
func tmRate(bands []tax.TaxBand, prefix string) int {
	for _, b := range bands {
		if prefix >= b.PostalPrefixFrom && prefix <= b.PostalPrefixTo {
			return b.RateBasisPoints
		}
	}
	return 0
}

func (m *taxModel) rateFor(t *rapid.T) {
	if len(m.tables) == 0 {
		return
	}
	tt := rapid.SampledFrom(m.tables).Draw(t, "table")
	prefix := rapid.SampledFrom(tmPrefixes).Draw(t, "prefix")
	if got, want := tt.t.RateFor(prefix), tmRate(tt.bands, prefix); got != want {
		t.Fatalf("RateFor(%s) on %s = %d, want %d", prefix, tt.id, got, want)
	}
	m.cov.ran(fmt.Sprintf("rate:%t", tmRate(tt.bands, prefix) > 0))
}

func (m *taxModel) advance(t *rapid.T) {
	m.now = m.now.Add(time.Duration(rapid.IntRange(0, 90).Draw(t, "seconds")) * time.Second)
}

// tmView is the observable face of a table.
type tmView struct {
	ID          tax.ID
	Version     int64
	State       tax.State
	Bands       []tax.TaxBand
	PublishedAt time.Time
}

// check is the invariant: every table agrees with the model, at most one is CURRENT, versions strictly increase along
// the chain while it is unbroken, and every table survives Snapshot/Restore unchanged.
func (m *taxModel) check(t *rapid.T) {
	current := 0
	for _, tt := range m.tables {
		want := tmView{ID: tt.id, Version: tt.version, State: tax.StateCurrent, Bands: tt.bands, PublishedAt: tt.publishedAt}
		if tt.superseded {
			want.State = tax.StateSuperseded
		} else {
			current++
		}
		got := tmView{ID: tt.t.ID(), Version: tt.t.Version(), State: tt.t.State(), Bands: tt.t.Bands(), PublishedAt: tt.t.PublishedAt()}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("table = %+v, model = %+v", got, want)
		}
		snap := tt.t.Snapshot()
		back, err := tax.Restore(snap)
		if err != nil || !reflect.DeepEqual(back.Snapshot(), snap) {
			t.Fatalf("Snapshot/Restore of %s: %v", tt.id, err)
		}
	}
	if current > 1 {
		t.Fatalf("%d CURRENT tables", current)
	}
}

func (m *taxModel) state() string {
	superseded := 0
	for _, tt := range m.tables {
		if tt.superseded {
			superseded++
		}
	}
	switch {
	case len(m.tables) == 0:
		return "NONE"
	case m.current() == nil:
		return "NO_CURRENT"
	case superseded > 0:
		return "CHAIN"
	default:
		return "CURRENT"
	}
}

func runTaxModel(t *testing.T, cov *modelCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		m := &taxModel{cov: cov, now: t0}
		cov.repeat(t, map[string]func(*rapid.T){
			"publish": m.publish, "supersede": m.supersede, "rateFor": m.rateFor, "advance": m.advance,
		}, m.check, m.state)
	})
}

// TestTaxTableChainModelProp is the model-based test of the TaxTable aggregate and its publication chain.
func TestTaxTableChainModelProp(t *testing.T) { runTaxModel(t, nil) }

// TestTaxTableChainModelPropCoverage: at rapid's default 100 checks every command runs, every refusal is drawn, a
// chain of supersessions forms, and a run reaches a state with no CURRENT table.
func TestTaxTableChainModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	runTaxModel(t, cov)
	outcomes := []string{"ok:Publish", "ok:chain", "ok:Supersede", "refused:superseded", "refused:badId", "refused:versionRange", "refused:stale", "rate:true", "rate:false"}
	for _, f := range tmFaultNames() {
		outcomes = append(outcomes, "refused:"+f)
	}
	cov.require(t, outcomes, []string{"NONE", "CURRENT", "CHAIN", "NO_CURRENT"})
}
