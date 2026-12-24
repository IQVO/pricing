# ADR 0012: The consumer group waits for its topic before joining

- Status: Accepted (2026-12-15). Additive: no contract, schema, environment variable or readiness change.
- Applies the fleet fix first made in inbound-receiving (its ADR 0028) to the one group consumer of this service.
- Builds on [ADR 0003](/docs/adr/0003-consumed-contracts-and-local-read-model) (the consumed topic and group).

## Context

`cmd/api` runs one group consumer, the offer-availability consumer (`NewOfferAvailabilityConsumer`, built by
`newConsumer`), over `retailnetwork.offer-availability.events` under `OFFER_AVAILABILITY_CONSUMER_GROUP`.
`newConsumer` is the only `kafkago.NewReader` call site that joins a group in this repository. That topic does not
exist on a fresh cluster until offer-availability has published once (the broker auto-creates topics on first write;
this service never creates one). On kafka-go v0.4.51 a group that joins before its topic exists is unrecoverable
without a restart:

- `kafkago.NewReader` starts the consumer group join at **construction**, not at the first fetch.
- kafka-go's group leader tolerates a missing topic and returns a generation with **empty assignments**.
- `WatchPartitionChanges` is off (the default, and this repository's reader), so nothing triggers the rebalance when
  the topic later appears: the heartbeat keeps the empty generation alive and the reader stays silent. Prices can then
  never be created, because the local catalogue view stays empty (`ErrUnknownCatalogItem`).

Red-first evidence: `TestOfferAvailabilityConsumerPicksUpTopicCreatedAfterStart`
(`internal/adapters/inbound/kafka/topic_wait_integration_test.go`) starts the real consumer against a testcontainers
Kafka (`confluentinc/confluent-local:7.6.1`, `auto.create.topics.enable=false`, group coordinator bootstrapped first)
before the topic exists, creates the topic 3 s later and publishes one valid `CatalogItemCreated`. On unmodified
`develop` it fails: `timed out after 60s waiting for: the consumer picked the topic up after it appeared`; with the
wait it passes.

Two near-misses hide the defect on other setups, and the test is built around them: on a broker with
`auto.create.topics.enable=true` the consumer's own metadata round trips create the topic, so the missing-topic window
never exists (the shared `kafkatest` broker auto-creates, so this test starts its own); and on a fresh cluster the FIRST
group join fails for several seconds with `[15] Group Coordinator Not Available` while the internal offsets topic
bootstraps, so a topic appearing inside that window beats the first successful join. The test bootstraps the
coordinator with a throwaway group first.

## Decision

1. `Consumer.Run` waits (`topicWait`) until the consumed topic exists with a leader, polling the broker metadata, and
   only then builds its reader (`lazyReader`): the join starts inside `kafkago.NewReader`, so the reader must not exist
   before the wait ends. `newConsumer` no longer builds the reader; `Run` does, exactly once, and `Close` before `Run`
   releases only the dead-letter writer. A `Reader` injected on the struct (unit-test fakes) is used as-is.
2. The consumer reads exactly one topic, so it waits for that one topic. The wait takes a topic list, so a consumer that
   reads several topics waits for **all** of them before its reader is built; none exists here today.
3. Wait semantics: capped exponential backoff (250 ms doubling to 5 s), **no upper bound**, one INFO log per ~10 s
   naming the missing topics (`consumed topics do not exist yet; the consumer group has not joined`), and a cancelled
   context returns the context error (`cmd/api` already treats `context.Canceled` as a clean stop). A probe error
   (broker down at boot) is retried exactly like a missing topic.
4. The probe never creates a topic. Each poll uses a FRESH `kafkago.Transport` (a shared transport serves metadata from
   its cached layout and would keep answering "does not exist" after the topic appeared); the transport's own discovery
   request asks for all topics and never names, or auto-creates, a missing one.
5. Topics stay OUT of `/readyz`. The wait sits in the consumer start path only.

## Consequences

- A fresh cluster converges without a pod restart: offer-availability's first write creates the topic, the wait ends,
  the group joins, the catalogue view fills.
- A Kafka outage at boot no longer fails the consumer with a dial error: the wait retries (logging at most every
  ~10 s). A broker going away AFTER a successful join is unchanged (the loop's bounded fetch retry, then the worker
  returns and the process exits).
- Group-less readers are not sites and are untouched: the partition readers of `internal/testing/kafkatest`
  (`ReadN`, `ReadKeyed`). The relay's writer and the dead-letter writer keep `AllowAutoTopicCreation`.
- No older ADR recorded this limit, so the index carries no status note; the row for this ADR is the record.
- The wait is a local copy (no shared module across repositories), as in the other fleet repositories that adopt it.

## Out of scope

- A `/readyz` change (readiness checks the broker, not the topics).
- kafka-go's `WatchPartitionChanges` as the alternative: a broader behavioural change than waiting once at startup, not
  verified against this defect.
- Topic creation by the service.
