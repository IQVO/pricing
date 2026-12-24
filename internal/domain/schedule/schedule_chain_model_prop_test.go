package schedule_test

import (
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/pricing/internal/domain/schedule"
	"github.com/IQVO/pricing/internal/domain/shared"
)

// smSpeedOrder is the documented order of the published tiers: fastest first, CONSOLIDATED last when declared.
var smSpeedOrder = []shared.Tier{shared.TierSameDay, shared.TierNextDay, shared.TierTwoDay, shared.TierStandard, shared.TierConsolidated}

// smSchedule is what the model knows about one published schedule; tiers are kept in the model's speed order.
type smSchedule struct {
	s           *schedule.DeliveryChargeSchedule
	id          schedule.ID
	version     int64
	tiers       []schedule.TierCharge
	superseded  bool
	publishedAt time.Time
}

// scheduleModel drives the publication chain the way the use case does (Publish against the version of the CURRENT
// schedule, then Supersede the previous one), plus direct Supersede commands and ChargeFor lookups around the
// free-over thresholds. It predicts every refusal in the order the rules apply (id, version range, tier rows, stale
// version), the DeliveryChargeScheduleChanged of every accepted publication, and the charge of every lookup.
type scheduleModel struct {
	cov       *modelCoverage
	now       time.Time
	schedules []*smSchedule
	seq       int
}

func (m *scheduleModel) current() *smSchedule {
	for _, s := range m.schedules {
		if !s.superseded {
			return s
		}
	}
	return nil
}

func (m *scheduleModel) currentVersion() int64 {
	if c := m.current(); c != nil {
		return c.version
	}
	return 0
}

// smTierFaults are the faults injected into an otherwise complete tier list, with the refusal each one must get.
var smTierFaults = map[string]error{
	"incomplete": schedule.ErrIncompleteChargeSchedule, "duplicate": shared.ErrValidation, "badTier": shared.ErrValidation,
	"negativeCharge": shared.ErrNegativeAmount, "chargeCurrency": shared.ErrCurrencyMismatch, "overMax": shared.ErrValidation,
	"negativeFreeOver": shared.ErrNegativeAmount, "freeOverCurrency": shared.ErrCurrencyMismatch,
}

var smFaultNames = []string{"incomplete", "duplicate", "badTier", "negativeCharge", "chargeCurrency", "overMax", "negativeFreeOver", "freeOverCurrency"}

// drawTiers draws the four classic tiers in a random order, sometimes CONSOLIDATED too, each with an optional
// free-over threshold (including an explicit 0: free for any goods), and in some draws one fault.
func drawTiers(t *rapid.T) ([]schedule.TierCharge, string) {
	n := 4
	if rapid.Bool().Draw(t, "consolidated") {
		n = 5
	}
	order := rapid.Permutation(smSpeedOrder[:n]).Draw(t, "order")
	tiers := make([]schedule.TierCharge, n)
	for i, tier := range order {
		tiers[i] = schedule.TierCharge{Tier: tier, Charge: brl(rapid.SampledFrom([]int64{0, 1, 500, 2990, shared.MaxMinor}).Draw(t, "charge"))}
		if rapid.Bool().Draw(t, "hasFreeOver") {
			tiers[i].FreeOver = brl(rapid.SampledFrom([]int64{0, 1, 15000, 30000}).Draw(t, "freeOver"))
		}
	}
	fault := ""
	if rapid.IntRange(0, 2).Draw(t, "faulty") == 0 {
		fault = rapid.SampledFrom(smFaultNames).Draw(t, "fault")
	}
	i := rapid.IntRange(0, n-1).Draw(t, "faultAt")
	switch fault {
	case "incomplete": // drop a classic tier (CONSOLIDATED is optional)
		for tiers[i].Tier == shared.TierConsolidated {
			i = (i + 1) % n
		}
		tiers = append(tiers[:i:i], tiers[i+1:]...)
	case "duplicate":
		tiers = append(tiers, tiers[i])
	case "badTier":
		tiers = append(tiers, schedule.TierCharge{Tier: "OVERNIGHT", Charge: brl(1)})
	case "negativeCharge":
		tiers[i].Charge.AmountMinor = -1
	case "chargeCurrency":
		tiers[i].Charge.Currency = "USD"
	case "overMax":
		tiers[i].Charge.AmountMinor = shared.MaxMinor + 1
	case "negativeFreeOver":
		tiers[i].FreeOver = brl(-1)
	case "freeOverCurrency":
		tiers[i].FreeOver = shared.Money{AmountMinor: 100, Currency: "USD"}
	}
	return tiers, fault
}

// smInSpeedOrder is the model's ordering: walk the documented order, keep the declared rows.
func smInSpeedOrder(tiers []schedule.TierCharge) []schedule.TierCharge {
	var out []schedule.TierCharge
	for _, tier := range smSpeedOrder {
		for _, tc := range tiers {
			if tc.Tier == tier {
				out = append(out, tc)
			}
		}
	}
	return out
}

func (m *scheduleModel) drawVersion(t *rapid.T) int64 {
	cur := m.currentVersion()
	return rapid.OneOf(
		rapid.Int64Range(cur+1, cur+3), rapid.Int64Range(cur+1, cur+3),
		rapid.Just(cur), rapid.Just(cur-1), rapid.SampledFrom([]int64{0, shared.MaxInt32, shared.MaxInt32 + 1}),
	).Draw(t, "version")
}

// predict names the refusal the model expects, in the order the rules apply; "" means accepted.
func (m *scheduleModel) predict(id schedule.ID, version int64, fault string) (string, error) {
	switch {
	case id == "":
		return "badId", shared.ErrValidation
	case version < 1 || version > shared.MaxInt32:
		return "versionRange", shared.ErrValidation
	case fault != "":
		return fault, smTierFaults[fault]
	case version <= m.currentVersion():
		return "stale", schedule.ErrNonIncreasingVersion
	}
	return "", nil
}

func (m *scheduleModel) publish(t *rapid.T) {
	m.seq++
	id := schedule.ID(fmt.Sprintf("schedule-%d", m.seq))
	if rapid.IntRange(0, 9).Draw(t, "badId") == 0 {
		id = ""
	}
	version := m.drawVersion(t)
	tiers, fault := drawTiers(t)
	label, wantErr := m.predict(id, version, fault)
	s, events, err := schedule.Publish(id, version, tiers, m.currentVersion(), cur, m.now)
	if wantErr != nil {
		if !errors.Is(err, wantErr) || s != nil || events != nil {
			t.Fatalf("Publish(%q, v%d, %s) = %v, %v, %v; want %v", id, version, label, s, events, err, wantErr)
		}
		m.cov.ran("refused:" + label)
		return
	}
	if err != nil {
		t.Fatalf("Publish(%q, v%d, %+v): %v", id, version, tiers, err)
	}
	ordered := smInSpeedOrder(tiers)
	want := []shared.Event{schedule.DeliveryChargeScheduleChanged{Header: shared.Header{Version: version, At: m.now}, ScheduleID: id, Tiers: ordered}}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("Publish raised %+v, want %+v", events, want)
	}
	if prev := m.current(); prev != nil {
		if err := prev.s.Supersede(); err != nil {
			t.Fatalf("Supersede of the previous CURRENT schedule: %v", err)
		}
		prev.superseded = true
		m.cov.ran("ok:chain")
	}
	m.schedules = append([]*smSchedule{{s: s, id: id, version: version, tiers: ordered, publishedAt: m.now}}, m.schedules...)
	m.cov.ran("ok:Publish")
}

func (m *scheduleModel) supersede(t *rapid.T) {
	if len(m.schedules) == 0 || rapid.IntRange(0, 3).Draw(t, "rare") != 0 {
		return
	}
	s := rapid.SampledFrom(m.schedules).Draw(t, "schedule")
	err := s.s.Supersede()
	if s.superseded {
		if !errors.Is(err, shared.ErrIllegalTransition) {
			t.Fatalf("Supersede of a SUPERSEDED schedule: %v, want ErrIllegalTransition", err)
		}
		m.cov.ran("refused:superseded")
		return
	}
	if err != nil {
		t.Fatalf("Supersede of the CURRENT schedule: %v", err)
	}
	s.superseded = true
	m.cov.ran("ok:Supersede")
}

// smCharge is the model's charge: the declared row's charge, zero once the goods reach its free-over threshold; an
// undeclared CONSOLIDATED is free; any other undeclared tier is refused. label says which case it was.
func smCharge(tiers []schedule.TierCharge, tier shared.Tier, goods int64) (int64, string, error) {
	for _, tc := range tiers {
		if tc.Tier != tier {
			continue
		}
		if tc.FreeOver != (shared.Money{}) && goods >= tc.FreeOver.AmountMinor {
			return 0, "free", nil
		}
		return tc.Charge.AmountMinor, "charged", nil
	}
	if tier == shared.TierConsolidated {
		return 0, "consolidatedFree", nil
	}
	return 0, "unknownTier", shared.ErrValidation
}

func (m *scheduleModel) chargeFor(t *rapid.T) {
	if len(m.schedules) == 0 {
		return
	}
	s := rapid.SampledFrom(m.schedules).Draw(t, "schedule")
	tier := rapid.SampledFrom(append([]shared.Tier{"OVERNIGHT"}, smSpeedOrder...)).Draw(t, "tier")
	goods := rapid.SampledFrom([]int64{0, 1, 14999, 15000, 29999, 30000, shared.MaxMinor}).Draw(t, "goods")
	want, label, wantErr := smCharge(s.tiers, tier, goods)
	got, err := s.s.ChargeFor(tier, brl(goods))
	switch {
	case wantErr != nil && !errors.Is(err, wantErr):
		t.Fatalf("ChargeFor(%s, %d) err = %v, want %v", tier, goods, err, wantErr)
	case wantErr == nil && (err != nil || got != brl(want)):
		t.Fatalf("ChargeFor(%s, %d) on %s = %+v, %v; want %d %s", tier, goods, s.id, got, err, want, cur)
	}
	m.cov.ran("charge:" + label)
}

func (m *scheduleModel) advance(t *rapid.T) {
	m.now = m.now.Add(time.Duration(rapid.IntRange(0, 90).Draw(t, "seconds")) * time.Second)
}

type smView struct {
	ID          schedule.ID
	Version     int64
	State       schedule.State
	Tiers       []schedule.TierCharge
	PublishedAt time.Time
}

// check is the invariant: every schedule agrees with the model, at most one is CURRENT, and every schedule survives
// Snapshot/Restore unchanged.
func (m *scheduleModel) check(t *rapid.T) {
	current := 0
	for _, s := range m.schedules {
		want := smView{ID: s.id, Version: s.version, State: schedule.StateCurrent, Tiers: s.tiers, PublishedAt: s.publishedAt}
		if s.superseded {
			want.State = schedule.StateSuperseded
		} else {
			current++
		}
		got := smView{ID: s.s.ID(), Version: s.s.Version(), State: s.s.State(), Tiers: s.s.Tiers(), PublishedAt: s.s.PublishedAt()}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("schedule = %+v, model = %+v", got, want)
		}
		snap := s.s.Snapshot()
		back, err := schedule.Restore(snap)
		if err != nil || !reflect.DeepEqual(back.Snapshot(), snap) {
			t.Fatalf("Snapshot/Restore of %s: %v", s.id, err)
		}
	}
	if current > 1 {
		t.Fatalf("%d CURRENT schedules", current)
	}
}

func (m *scheduleModel) state() string {
	superseded := 0
	for _, s := range m.schedules {
		if s.superseded {
			superseded++
		}
	}
	switch {
	case len(m.schedules) == 0:
		return "NONE"
	case m.current() == nil:
		return "NO_CURRENT"
	case superseded > 0:
		return "CHAIN"
	default:
		return "CURRENT"
	}
}

func runScheduleModel(t *testing.T, cov *modelCoverage) {
	rapid.Check(t, func(t *rapid.T) {
		m := &scheduleModel{cov: cov, now: t0}
		cov.repeat(t, map[string]func(*rapid.T){
			"publish": m.publish, "supersede": m.supersede, "chargeFor": m.chargeFor, "advance": m.advance,
		}, m.check, m.state)
	})
}

// TestChargeScheduleChainModelProp is the model-based test of the DeliveryChargeSchedule aggregate and its
// publication chain.
func TestChargeScheduleChainModelProp(t *testing.T) { runScheduleModel(t, nil) }

// TestChargeScheduleChainModelPropCoverage: at rapid's default 100 checks every command runs, every refusal is drawn,
// every charge case is looked up, a chain forms and a run reaches a state with no CURRENT schedule.
func TestChargeScheduleChainModelPropCoverage(t *testing.T) {
	cov := newModelCoverage()
	runScheduleModel(t, cov)
	outcomes := []string{
		"ok:Publish", "ok:chain", "ok:Supersede", "refused:superseded", "refused:badId", "refused:versionRange", "refused:stale",
		"charge:free", "charge:charged", "charge:consolidatedFree", "charge:unknownTier",
	}
	for _, f := range smFaultNames {
		outcomes = append(outcomes, "refused:"+f)
	}
	cov.require(t, outcomes, []string{"NONE", "CURRENT", "CHAIN", "NO_CURRENT"})
}
