package kafka_test

import (
	"encoding/json"
	"errors"
	"testing"

	kafkaconsumer "github.com/IQVO/pricing/internal/adapters/inbound/kafka"
)

var fuzzedTypes = []string{
	kafkaconsumer.TypeCatalogItemCreated, kafkaconsumer.TypeCatalogItemDiscontinued,
	"com.retailnetwork.somebody.else.Unrelated",
}

// FuzzConsumersOfferAvailabilityEventData drives the real use cases (in-memory store, never-failing fakes) with a
// well-formed CloudEvent around ANY data payload: it never panics and the outcome is either handled
// (nil) or classified as poison (dead-lettered). No other error is allowed: the run loop would retry a
// message that can never succeed.
func FuzzConsumersOfferAvailabilityEventData(f *testing.F) {
	f.Add(uint8(0), []byte(`{"catalogItemId":"sku-1"}`))
	f.Add(uint8(1), []byte(`{"catalogItemId":"sku-1","title":"x"}`))
	f.Add(uint8(0), []byte(`{"catalogItemId":"bad id!"}`))
	f.Add(uint8(1), []byte(`[1]`))
	f.Add(uint8(2), []byte(`null`))
	f.Fuzz(func(t *testing.T, typeIdx uint8, data []byte) {
		r := newRig(t)
		typ := fuzzedTypes[int(typeIdx)%len(fuzzedTypes)]
		env := map[string]any{
			"specversion": "1.0", "id": "ev-1", "source": "/fuzz", "type": typ, "subject": "subject-1",
			"time": "2026-10-25T10:00:00Z", "datacontenttype": "application/json",
		}
		if json.Valid(data) {
			env["data"] = json.RawMessage(data)
		} else {
			env["data"] = string(data)
		}
		raw, err := json.Marshal(env)
		if err != nil {
			t.Skip()
		}
		if err := r.consumer.HandleMessage(t.Context(), raw); err != nil && !errors.Is(err, kafkaconsumer.ErrPoison) {
			t.Fatalf("%s returned a retryable error %v for %s data %q", r.consumer.Name, err, typ, data)
		}
	})
}

// FuzzConsumersOfferAvailabilityRawMessage: any bytes on the topic never panic the consumer and are skipped (nil).
func FuzzConsumersOfferAvailabilityRawMessage(f *testing.F) {
	f.Add([]byte(`{}`))
	f.Add([]byte(`not json`))
	f.Add([]byte{0x00, 0xff, '{'})
	f.Fuzz(func(t *testing.T, raw []byte) {
		r := newRig(t)
		if err := r.consumer.HandleMessage(t.Context(), raw); err != nil {
			t.Fatalf("%s returned %v for raw %q", r.consumer.Name, err, raw)
		}
	})
}
