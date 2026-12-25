package kafka

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/IQVO/pricing/internal/application/outbox"
)

// producerTracerName is the instrumentation scope of the relay's spans.
const producerTracerName = "pricing/outbound/kafka"

// startPublishSpan starts the producer span of one relayed message. Its parent
// is the trace context stored in the message headers at write time; the
// headers are published unchanged, so a consumer still parents on the request
// that raised the event, not on a later relay pass.
func startPublishSpan(ctx context.Context, m outbox.Message) trace.Span {
	carrier := propagation.MapCarrier{}
	for _, h := range m.Headers {
		carrier[h.Key] = h.Value
	}
	_, span := otel.Tracer(producerTracerName).Start(otel.GetTextMapPropagator().Extract(ctx, carrier),
		"kafka.publish "+m.Topic,
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(
			semconv.MessagingSystemKafka,
			semconv.MessagingDestinationName(m.Topic),
			semconv.MessagingOperationName("publish"),
			semconv.CloudEventsEventType(m.EventType),
		),
	)
	return span
}
