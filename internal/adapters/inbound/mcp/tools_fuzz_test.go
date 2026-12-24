package mcp_test

import (
	"strings"
	"testing"
)

// FuzzToolIdentifierArgs: ANY identifier string given to the two read tools returns a tool result and never a
// protocol error or an internal-error: either the seeded item (only for its exact id) or validation-failed /
// not-found. The in-memory store never fails, so an internal error would mean a client value broke a dependency.
func FuzzToolIdentifierArgs(f *testing.F) {
	for _, s := range []string{"", " ", "sku-1", "q-1", "a\x00b", strings.Repeat("x", 129), "\xff\xfe", "../etc"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, id string) {
		h := newHarness(t)
		h.priced("sku-1", 1000)
		for _, c := range []struct{ tool, field string }{{"get_item_price", "catalogItemId"}, {"get_price_quote", "quoteId"}} {
			res := call(t, h.session, c.tool, map[string]any{c.field: id})
			if !res.IsError {
				if c.tool != "get_item_price" || id != "sku-1" {
					t.Fatalf("%s(%q) succeeded", c.tool, id)
				}
				continue
			}
			if got := text(res); !strings.HasPrefix(got, "validation-failed: ") && !strings.HasPrefix(got, "not-found: ") {
				t.Fatalf("%s(%q): error text %q is neither validation-failed nor not-found", c.tool, id, got)
			}
		}
	})
}
