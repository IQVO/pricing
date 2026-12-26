# ADR 0013: Fleet observability standard v2

## Status

Accepted (2026-12-25). Extends [ADR 0005](/docs/adr/0005-fleet-observability-standard).

## Context

ADR 0005 gave the three binaries telemetry setup, trace-correlated JSON logs, server spans, outbox
`traceparent`, a consumer span and the `pricing.quotes.issued` counter. The fleet's second standard
closes what it left open: database queries and Kafka publishes were invisible in traces, MCP tool calls
had no span, the three routers had drifted apart, and a consumer's failure log lines carried no trace id.

## Decision

1. **One HTTP chain**, `httpobs.UseObservability`, on REST, MCP and A2A: `RequestID`, otelchi span,
   request-duration and active-request metrics, request log, `Recoverer`; `/healthz` and `/readyz` are
   excluded from all of them. `internal/adapters/inbound/requestlog` moved to `internal/adapters/httpobs`
   (the MCP and A2A binaries may not import the REST adapter). The request log line is unchanged.
2. **Postgres.** Every pool sets the `otelpgx` tracer (statement text, never bound values) and records pool
   statistics. `otelpgx` adds child spans only, so background polling creates no root traces.
3. **Kafka.** One `kafka.publish <topic>` producer span per relayed or dead-lettered message, parented to
   the trace stored in its headers. The headers are published unchanged, so consumers still parent on the
   request that raised the event. A failed consumer attempt's log lines carry that attempt's span ids.
4. **MCP and A2A.** One span per tool call (`mcp.tool <name>`) and skill call. Span errors carry the error
   slug or problem title, never a detail that may quote client input. A skill id that is not advertised is
   named `unknown`.
5. A fitness test fails the build on a JSON log handler without trace ids or an untraced `pgxpool`.

No API, event, schema, migration or auth change. This service makes no outbound HTTP call, so there is no
client transport to wrap.

## Consequences

Each relayed message and each query under a span adds a span; volume in the Collector grows accordingly.
A consumer added later must go through `handleTraced`; a new Kafka writer must open its own producer span.

## Redaction

Error text can quote payload and row values, so none of these sinks records it raw: `outbound/pgtrace` redacts otelpgx errors (SQLSTATE kept), `cloudevents.DataAs` and `Decode` name only the kind and field of a decode failure, and consumer logs, spans and `x-dlq-error` use `errdesc.Safe`.
