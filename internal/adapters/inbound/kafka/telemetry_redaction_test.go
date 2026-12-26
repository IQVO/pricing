package kafka

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	ce "github.com/cloudevents/sdk-go/v2/event"
	kafkago "github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/IQVO/pricing/internal/application/usecases"
)

type redactWriter struct{ msgs []kafkago.Message }

func (w *redactWriter) WriteMessages(_ context.Context, msgs ...kafkago.Message) error {
	w.msgs = append(w.msgs, msgs...)
	return nil
}

func (w *redactWriter) Close() error { return nil }

type quotingDBError struct{}

func (quotingDBError) Error() string    { return `invalid input syntax: "s3cret@example.com"` }
func (quotingDBError) SQLState() string { return "22P02" }

// telemetryOf runs one message through the dead-lettering path and returns
// everything it wrote to logs, spans and dead-letter headers.
func telemetryOf(t *testing.T, handlers map[string]HandlerFunc, value string) string {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	dlq := &redactWriter{}
	c := &Consumer{Name: "redaction", Topic: "t", Handlers: handlers, Logger: logger, DLQ: dlq, DeadLetterInvalid: true}
	loop := consumeLoop{
		handle: c.handleTraced, logger: logger, name: c.Name, maxAttempts: 2,
		deadLetter: func(ctx context.Context, msg kafkago.Message, cause error) error {
			return publishDeadLetter(ctx, dlq, "t.dlq", msg, cause)
		},
	}
	noSleep := func(context.Context, time.Duration) error { return nil }
	msg := kafkago.Message{Topic: "t", Value: []byte(value)}
	if err := loop.handleWithDeadLetter(context.Background(), RetryPolicy{}.withDefaults(), noSleep, msg); err != nil {
		t.Fatalf("handle: %v", err)
	}

	out := logs.String()
	for _, m := range dlq.msgs {
		for _, h := range m.Headers {
			out += " " + string(h.Value)
		}
	}
	for _, s := range rec.Ended() {
		out += fmt.Sprint(" ", s.Status().Description, s.Attributes(), s.Events())
	}
	return out
}

// A message that cannot be applied must not copy its payload, or an error text
// quoting it, into the log, the spans or the dead-letter headers.
func TestConsumer_PayloadStaysOutOfTelemetry(t *testing.T) {
	const head = `{"specversion":"1.0","id":"e1","source":"/s","type":"` + TypeCatalogItemCreated + `",`
	decode := offerAvailabilityHandlers(usecases.Consumer{})
	failing := map[string]HandlerFunc{TypeCatalogItemCreated: func(context.Context, ce.Event) error {
		return errors.Join(errors.New("save item"), quotingDBError{})
	}}
	for name, tc := range map[string]struct {
		handlers map[string]HandlerFunc
		value    string
	}{
		"wrong type":    {decode, head + `"data":{"catalogItemId":{"v":"s3cret@example.com"}}}`},
		"not an object": {decode, head + `"data":"s3cret@example.com"}`},
		"bad envelope":  {decode, head + `"time":"s3cret@example.com","data":{}}`},
		"specversion":   {decode, `{"specversion":"s3cret","id":"e1","source":"/s","type":"x"}`},
		"db error":      {failing, head + `"data":{}}`},
	} {
		t.Run(name, func(t *testing.T) {
			if out := telemetryOf(t, tc.handlers, tc.value); strings.Contains(out, "s3cret") {
				t.Errorf("value leaked: %s", out)
			}
		})
	}
}
