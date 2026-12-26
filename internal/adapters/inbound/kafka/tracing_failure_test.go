package kafka

import (
	"context"
	"errors"
	"testing"

	kafkago "github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type stubDLQ struct{ err error }

func (s stubDLQ) WriteMessages(context.Context, ...kafkago.Message) error { return s.err }
func (s stubDLQ) Close() error                                            { return nil }

func TestDeadLetterPublishHasAProducerSpan(t *testing.T) {
	tp, prop := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	t.Cleanup(func() { otel.SetTracerProvider(tp); otel.SetTextMapPropagator(prop) })
	recorder := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	otel.SetTextMapPropagator(propagation.TraceContext{})

	msg := kafkago.Message{Topic: "t", Headers: []kafkago.Header{{Key: "traceparent", Value: []byte(publisherTraceparent)}}}
	boom := errors.New("broker down")
	if err := publishDeadLetter(context.Background(), stubDLQ{err: boom}, "t.dlq", msg, boom); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	spans := recorder.Ended()
	if len(spans) != 1 || spans[0].SpanKind() != trace.SpanKindProducer || spans[0].Name() != "kafka.publish t.dlq" || spans[0].Status().Code != codes.Error {
		t.Fatalf("spans = %v, want one errored producer span", spans)
	}
	if got := spans[0].Parent().SpanID().String(); got != "00f067aa0ba902b7" {
		t.Errorf("parent = %s, want the message's", got)
	}
}

func TestFailedAttemptContextCarriesTheConsumerSpan(t *testing.T) {
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}})
	err := errors.Join(&tracedError{err: errPoison, span: sc})
	if got := trace.SpanContextFromContext(errContext(context.Background(), err)); !got.Equal(sc) {
		t.Errorf("span context = %v, want %v", got, sc)
	}
	if !errors.Is(err, errPoison) {
		t.Error("the wrapper hides the cause")
	}
}
