package kafka_test

import (
	"context"
	"errors"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/IQVO/pricing/internal/adapters/outbound/kafka"
	"github.com/IQVO/pricing/internal/application/outbox"
)

func TestSinkStartsOneProducerSpanPerMessage(t *testing.T) {
	tp, prop := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	t.Cleanup(func() { otel.SetTracerProvider(tp); otel.SetTextMapPropagator(prop) })
	recorder := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	otel.SetTextMapPropagator(propagation.TraceContext{})

	const stored = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	w := &fakeWriter{err: errors.New("broker down")}
	_ = kafka.Sink{W: w}.Send(context.Background(),
		outbox.Message{Topic: "t1", Headers: []outbox.Header{{Key: "traceparent", Value: stored}}},
		outbox.Message{Topic: "t2"})

	spans := recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("spans = %d, want 2", len(spans))
	}
	for _, s := range spans {
		if s.SpanKind() != trace.SpanKindProducer || s.Status().Code != codes.Error {
			t.Errorf("span %q: kind %v status %v, want an errored producer span", s.Name(), s.SpanKind(), s.Status().Code)
		}
		if s.Name() == "kafka.publish t1" && s.Parent().SpanID().String() != "00f067aa0ba902b7" {
			t.Errorf("parent = %s, want the stored span", s.Parent().SpanID())
		}
	}
	if got := string(w.got[0].Headers[0].Value); got != stored {
		t.Errorf("published traceparent = %s, want the stored one unchanged", got)
	}
}
