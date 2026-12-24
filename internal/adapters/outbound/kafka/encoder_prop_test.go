package kafka_test

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/IQVO/pricing/internal/adapters/kafka/cloudevents"
	"github.com/IQVO/pricing/internal/adapters/outbound/kafka"
	"github.com/IQVO/pricing/internal/domain/itemprice"
	"github.com/IQVO/pricing/internal/domain/quote"
	"github.com/IQVO/pricing/internal/domain/schedule"
	"github.com/IQVO/pricing/internal/domain/shared"
	"github.com/IQVO/pricing/internal/domain/tax"
)

// encWant is what the contract (ADR 0004/0006) says one event becomes on the wire.
type encWant struct {
	typ, subject, topic, schema string
}

// drawPublishedEvent draws one of the five published events with random ids, amounts and instants, and the envelope
// the contract prescribes for it, spelled out literally.
func drawPublishedEvent(t *rapid.T) (shared.Event, encWant) {
	id := rapid.StringMatching(`[A-Za-z0-9][A-Za-z0-9._:-]{0,15}`).Draw(t, "subject")
	at := t0.Add(time.Duration(rapid.Int64Range(0, 1e15).Draw(t, "atUs")) * time.Microsecond)
	h := shared.Header{Version: rapid.Int64Range(1, 1<<31).Draw(t, "version"), At: at}
	amount := rapid.Int64Range(0, shared.MaxMinor)
	events := "retailnetwork.pricing.events"
	prefix := "com.retailnetwork.storefront.pricing."
	switch rapid.IntRange(0, 4).Draw(t, "kind") {
	case 0:
		ev := itemprice.ItemPriceChanged{Header: h, CatalogItemID: itemprice.ID(id), Currency: "BRL",
			ListPriceMinor: amount.Draw(t, "list"), EffectivePriceMinor: amount.Draw(t, "effective")}
		return ev, encWant{prefix + "itemprice.ItemPriceChanged", id, events, "urn:retailnetwork:pricing:events:ItemPriceChanged:v1"}
	case 1:
		return itemprice.ItemPriceWithdrawn{Header: h, CatalogItemID: itemprice.ID(id)},
			encWant{prefix + "itemprice.ItemPriceWithdrawn", id, events, "urn:retailnetwork:pricing:events:ItemPriceWithdrawn:v1"}
	case 2:
		ev := schedule.DeliveryChargeScheduleChanged{Header: h, ScheduleID: schedule.ID(id), Tiers: []schedule.TierCharge{
			{Tier: shared.TierStandard, Charge: shared.Money{AmountMinor: amount.Draw(t, "charge"), Currency: "BRL"}},
		}}
		return ev, encWant{prefix + "deliverychargeschedule.DeliveryChargeScheduleChanged", id, events, "urn:retailnetwork:pricing:events:DeliveryChargeScheduleChanged:v1"}
	case 3:
		ev := tax.TaxTableChanged{Header: h, TaxTableID: tax.ID(id), Bands: []tax.TaxBand{
			{PostalPrefixFrom: "000", PostalPrefixTo: "999", RateBasisPoints: rapid.IntRange(0, tax.MaxRateBasisPoints).Draw(t, "rate")},
		}}
		return ev, encWant{prefix + "taxtable.TaxTableChanged", id, events, "urn:retailnetwork:pricing:events:TaxTableChanged:v1"}
	default:
		ev := quote.PriceQuoteIssued{Header: h, QuoteID: quote.ID(id), CartID: "cart-1", Currency: "BRL", TotalMinor: amount.Draw(t, "total"), ExpiresAt: at.Add(15 * time.Minute)}
		return ev, encWant{prefix + "pricequote.PriceQuoteIssued", id, "retailnetwork.pricing.analytics", "urn:retailnetwork:pricing:analytics:PriceQuoteIssued:v1"}
	}
}

// TestEncodeIsTheContractEnvelopeProp: a batch of published events encodes, in order, to one message each whose
// CloudEvents type, subject, Kafka key, topic and dataschema are the ones the contract prescribes, whose outbox
// columns agree with the decoded envelope, whose time is the event's instant, and whose ids are all distinct.
func TestEncodeIsTheContractEnvelopeProp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 6).Draw(t, "n")
		evs, wants := make([]shared.Event, n), make([]encWant, n)
		for i := range n {
			evs[i], wants[i] = drawPublishedEvent(t)
		}
		seq := 0
		msgs, err := (&kafka.Encoder{NewID: func() string { seq++; return fmt.Sprintf("id-%d", seq) }}).Encode(evs...)
		if err != nil || len(msgs) != n {
			t.Fatalf("Encode(%d events) = %d messages, %v", n, len(msgs), err)
		}
		ids := map[string]bool{}
		for i, msg := range msgs {
			e, err := cloudevents.Decode(msg.Value)
			if err != nil {
				t.Fatalf("message %d does not decode: %v", i, err)
			}
			w := wants[i]
			got := encWant{e.Type(), e.Subject(), msg.Topic, e.DataSchema()}
			if got != w || msg.EventType != w.typ || msg.Subject != w.subject || msg.DataSchema != w.schema ||
				!bytes.Equal(msg.Key, []byte(w.subject)) || msg.EventID != e.ID() || ids[e.ID()] || !e.Time().Equal(evs[i].OccurredAt()) {
				t.Fatalf("message %d = %+v (envelope %+v), want %+v", i, msg, got, w)
			}
			ids[e.ID()] = true
		}
	})
}
