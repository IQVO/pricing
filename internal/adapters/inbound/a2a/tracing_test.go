package a2a

import (
	"context"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestSkillSpansNeverCarryClientText(t *testing.T) {
	previous := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(previous) })
	recorder := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))

	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(`{"skill":"client-chosen"}`))
	answer(context.Background(), Deps{}, &a2asrv.ExecutorContext{Message: msg})

	spans := recorder.Ended()
	if len(spans) != 1 || spans[0].Name() != "a2a.skill unknown" {
		t.Fatalf("spans = %v, want one named a2a.skill unknown", spans)
	}
	if st := spans[0].Status(); st.Code != codes.Error || st.Description != "Unknown skill" {
		t.Errorf("status = %+v, want Error Unknown skill", st)
	}
}
