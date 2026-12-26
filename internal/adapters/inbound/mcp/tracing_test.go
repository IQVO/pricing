package mcp

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestToolCallsAreSpansThatRecordErrors(t *testing.T) {
	previous := otel.GetTracerProvider()
	t.Cleanup(func() { otel.SetTracerProvider(previous) })
	recorder := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))

	ctx := context.Background()
	serverT, clientT := mcp.NewInMemoryTransports()
	if _, err := NewServer(Deps{}).Connect(ctx, serverT, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()

	// A blank id is refused before any use case is reached.
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "get_item_price", Arguments: map[string]any{"catalogItemId": " "}})
	if err != nil || !res.IsError {
		t.Fatalf("res = %+v err = %v, want a tool error", res, err)
	}
	spans := recorder.Ended()
	if len(spans) != 1 || spans[0].Name() != "mcp.tool get_item_price" {
		t.Fatalf("spans = %v", spans)
	}
	if st := spans[0].Status(); st.Code != codes.Error || st.Description != "validation-failed" {
		t.Errorf("status = %+v, want Error validation-failed", st)
	}
}
