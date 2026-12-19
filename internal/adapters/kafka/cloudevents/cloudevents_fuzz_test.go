package cloudevents

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	ce "github.com/cloudevents/sdk-go/v2/event"
	"pgregory.net/rapid"
)

// FuzzDecodeAcceptsOnlyValidCloudEvents: ANY message value either decodes to a valid CloudEvents 1.0 event or is
// refused with an error wrapping ErrNotCloudEvent (the consumer's dead-letter classification); it never panics. An
// accepted event re-encodes to bytes that decode to the same id, source, type, subject and time (round trip).
func FuzzDecodeAcceptsOnlyValidCloudEvents(f *testing.F) {
	valid, err := New(sampleSpec())
	if err != nil {
		f.Fatal(err)
	}
	f.Add(valid)
	f.Add([]byte(`{"eventId":"x","eventType":"CatalogItemCreated","payload":{}}`))
	f.Add([]byte(`{"specversion":"0.3","id":"1","source":"/s","type":"t"}`))
	f.Add([]byte(`{"specversion":"1.0","id":"1","source":"/s","type":"t","time":"not-a-time"}`))
	f.Add([]byte(`{"specversion":"1.0","id":"","source":"/s","type":"t"}`))
	f.Add([]byte(`null`))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, value []byte) {
		e, err := Decode(value)
		if err != nil {
			if !errors.Is(err, ErrNotCloudEvent) {
				t.Fatalf("Decode(%q) = %v, not wrapping ErrNotCloudEvent", value, err)
			}
			if e.ID() != "" || e.Type() != "" {
				t.Fatalf("Decode(%q) refused but returned a non-zero event %v", value, e)
			}
			return
		}
		checkAcceptedEvent(t, value, e)
	})
}

// checkAcceptedEvent: an accepted event is valid CloudEvents 1.0 and survives a re-encode unchanged.
func checkAcceptedEvent(t *testing.T, value []byte, e ce.Event) {
	t.Helper()
	if e.SpecVersion() != SpecVersion || e.Validate() != nil || e.ID() == "" || e.Source() == "" || e.Type() == "" {
		t.Fatalf("Decode(%q) accepted an invalid event: %v", value, e)
	}
	again, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("re-encode %v: %v", e, err)
	}
	back, err := Decode(again)
	if err != nil || back.ID() != e.ID() || back.Source() != e.Source() || back.Type() != e.Type() ||
		back.Subject() != e.Subject() || !back.Time().Equal(e.Time()) {
		t.Fatalf("round trip of %q: %v %v", value, back, err)
	}
}

// TestNewDecodeRoundTripProp: for every spec with an id and a subject, Decode(New(spec)) is a CloudEvents 1.0 event
// with the documented source, type com.retailnetwork.<tier>.<context>.<entity>.<EventName>, the dataschema URN of its
// stream (version 1 when none is given), the subject, the instant (written in UTC on the wire) and the JSON data; an empty subject is
// refused.
func TestNewDecodeRoundTripProp(t *testing.T) {
	word := rapid.StringMatching(`[A-Za-z][A-Za-z0-9]{0,11}`)
	rapid.Check(t, func(t *rapid.T) {
		s := Spec{
			ID: rapid.StringMatching(`[a-f0-9-]{1,36}`).Draw(t, "id"), Entity: word.Draw(t, "entity"), EventName: word.Draw(t, "name"),
			Subject: rapid.StringMatching(`[A-Za-z0-9._:-]{0,20}`).Draw(t, "subject"),
			Time:    time.Unix(rapid.Int64Range(0, 4102444800).Draw(t, "unix"), rapid.Int64Range(0, 999999999).Draw(t, "nanos")).In(time.FixedZone("x", 3600)),
			Stream:  rapid.SampledFrom([]string{StreamEvents, StreamAnalytics}).Draw(t, "stream"), Version: rapid.IntRange(-1, 3).Draw(t, "version"),
			Data: samplePayload{Ref: word.Draw(t, "ref"), N: rapid.Int().Draw(t, "n")},
		}
		value, err := New(s)
		if s.Subject == "" {
			if err == nil {
				t.Fatalf("New accepted an empty subject: %s", value)
			}
			return
		}
		if err != nil {
			t.Fatalf("New(%+v): %v", s, err)
		}
		checkDecodedSpec(t, s, value)
	})
}

// checkDecodedSpec: Decode(New(s)) carries exactly what the spec and the contract say.
func checkDecodedSpec(t *rapid.T, s Spec, value []byte) {
	e, err := Decode(value)
	if err != nil {
		t.Fatalf("Decode(New(%+v)): %v", s, err)
	}
	want := max(s.Version, 1)
	if e.ID() != s.ID || e.Source() != "/retailnetwork/pricing" || e.Type() != "com.retailnetwork.storefront.pricing."+s.Entity+"."+s.EventName ||
		e.Subject() != s.Subject || !e.Time().Equal(s.Time) || e.Time().Location() != time.UTC ||
		e.DataSchema() != fmt.Sprintf("urn:retailnetwork:pricing:%s:%s:v%d", s.Stream, s.EventName, want) {
		t.Fatalf("Decode(New(%+v)) = %v", s, e)
	}
	var raw struct {
		Time string `json:"time"`
	}
	if err := json.Unmarshal(value, &raw); err != nil || !strings.HasSuffix(raw.Time, "Z") {
		t.Fatalf("time on the wire %q is not UTC (%v)", raw.Time, err)
	}
	var data samplePayload
	if err := json.Unmarshal(e.Data(), &data); err != nil || data != s.Data {
		t.Fatalf("data %s, want %+v (%v)", e.Data(), s.Data, err)
	}
}
