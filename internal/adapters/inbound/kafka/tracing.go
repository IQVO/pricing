package kafka

import (
	"context"
	"errors"

	kafkago "github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/IQVO/pricing/internal/application/errdesc"
)

// consumerTracerName is the instrumentation scope of the consumer spans.
const consumerTracerName = "pricing/inbound/kafka"

// headerCarrier adapts a kafka-go header slice to propagation.TextMapCarrier
// for READING the W3C traceparent/tracestate the producer's outbox relay
// published, so the consumer span becomes a child of the span that enqueued the
// event. kafka-go has no OTel instrumentation of its own. It is read-only: Set
// is a no-op because a consumer never re-injects into the message it read.
type headerCarrier struct {
	headers []kafkago.Header
}

var _ propagation.TextMapCarrier = headerCarrier{}

// Get returns the value of the first header with the given key, or "".
func (c headerCarrier) Get(key string) string {
	for _, h := range c.headers {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}

// Set is a no-op: see the type comment.
func (c headerCarrier) Set(string, string) {}

// Keys lists every header key present.
func (c headerCarrier) Keys() []string {
	keys := make([]string, 0, len(c.headers))
	for _, h := range c.headers {
		keys = append(keys, h.Key)
	}
	return keys
}

// handleTraced runs one handling attempt of msg inside a consumer span named
// "<topic> process", parented to the trace carried in the message headers (a
// message without them starts a new trace). The ctx the handlers receive
// carries that span, so the use case's logs get its trace_id and any event the
// handler enqueues continues the same trace. A returned error marks the span.
func (c *Consumer) handleTraced(ctx context.Context, msg kafkago.Message) error {
	topic := msg.Topic
	if topic == "" {
		topic = c.Topic
	}
	ctx = otel.GetTextMapPropagator().Extract(ctx, headerCarrier{headers: msg.Headers})
	ctx, span := otel.Tracer(consumerTracerName).Start(ctx, topic+" process",
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			semconv.MessagingSystemKafka,
			semconv.MessagingDestinationName(topic),
			semconv.MessagingOperationName("process"),
		),
	)
	defer span.End()

	err := c.HandleMessage(ctx, msg.Value)
	if err == nil {
		return nil
	}
	// A decode failure's text quotes the payload, which stays out of traces.
	if errors.Is(err, errBadPayload) {
		recordOn(span, errBadPayload)
	} else {
		recordOn(span, err)
	}
	return &tracedError{err: err, span: span.SpanContext()}
}

// tracedError carries the consumer span of a failed attempt to the run loop,
// whose log lines are written outside that span.
type tracedError struct {
	err  error
	span trace.SpanContext
}

func (e *tracedError) Error() string { return e.err.Error() }

func (e *tracedError) Unwrap() error { return e.err }

// errContext is ctx carrying the span err failed under, if any, so the log
// line about the failure gets its trace_id and span_id.
func errContext(ctx context.Context, err error) context.Context {
	var te *tracedError
	if errors.As(err, &te) {
		return trace.ContextWithSpanContext(ctx, te.span)
	}
	return ctx
}

// startDLQSpan starts the one producer span of a dead-letter publish. Its
// parent is the trace context the dead-lettered message already carries, and
// the headers are written unchanged, so a replay keeps the original parent.
func startDLQSpan(ctx context.Context, msg kafkago.Message) (context.Context, trace.Span) {
	ctx = otel.GetTextMapPropagator().Extract(ctx, headerCarrier{headers: msg.Headers})
	return otel.Tracer(consumerTracerName).Start(ctx, "kafka.publish "+msg.Topic,
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(
			semconv.MessagingSystemKafka,
			semconv.MessagingDestinationName(msg.Topic),
			semconv.MessagingOperationName("publish"),
		),
	)
}

func recordOn(span trace.Span, err error) {
	span.RecordError(errors.New(errdesc.Safe(err)))
	span.SetStatus(codes.Error, errdesc.Safe(err))
}

func endSpan(span trace.Span, err error) {
	if err != nil {
		recordOn(span, err)
	}
	span.End()
}
