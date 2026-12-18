package a2a

import (
	"encoding/json"
	"testing"
)

// FuzzSkillArgs: ANY argument bytes for the two read skills never panic and always get an answer: either the seeded
// item or quote (only when the arguments name it) or a 400/404 problem. A 500 would mean a client-controlled value
// reached a failing dependency (the in-memory store never fails).
func FuzzSkillArgs(f *testing.F) {
	for _, s := range []string{``, `{}`, `{"catalogItemId":"sku-1"}`, `{"quoteId":"q"}`, `{"catalogItemId":"a\u0000b"}`, `{"catalogItemId":1}`, `{"x":1}`, `{}}`, `null`} {
		f.Add(uint8(0), []byte(s))
		f.Add(uint8(1), []byte(s))
	}
	f.Fuzz(func(t *testing.T, which uint8, args []byte) {
		h := newHarness(t)
		h.priced("sku-1", 1000)
		skill := []string{skillItemPrice, skillQuoteStatus, "nope"}[int(which)%3]
		res, prob := run(t.Context(), h.deps, skillRequest{Skill: skill, Arguments: json.RawMessage(args)})
		if prob == nil {
			if skill != skillItemPrice || res.data.ItemPrice == nil || res.data.ItemPrice.CatalogItemID != "sku-1" || res.summary == "" {
				t.Fatalf("skill %s answered a result for %q: %+v", skill, args, res)
			}
			return
		}
		if prob.Status != 400 && prob.Status != 404 {
			t.Fatalf("skill %s with %q: problem %+v, want 400 or 404", skill, args, prob)
		}
	})
}
