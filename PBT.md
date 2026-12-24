# Property-based and fuzz tests

> Fleet rule: `.claude/rules/fleet/property-and-fuzz-testing.md`. Run: `make prop` (rapid, 1000 checks), `make fuzz-smoke` (every `Fuzz*`, 10s each).

## Fuzz targets (Go native fuzzing)

| Target | Package | Contract |
|---|---|---|
| `FuzzDecodeStrictAcceptsOnlyOneJSONValue` | `internal/adapters/inbound/a2a` | FuzzDecodeStrictAcceptsOnlyOneJSONValue: any bytes either decode or are rejected; an accepted document is one JSON value (trailing data, including a stray closing bracket, is never accepted), or empty (documented: an absent docume |
| `FuzzSkillArgs` | `internal/adapters/inbound/a2a` | FuzzSkillArgs: ANY argument bytes for the two read skills never panic and always get an answer: either the seeded item or quote (only when the arguments name it) or a 400/404 problem. A 500 would mean a client-controlled value rea |
| `FuzzToolIdentifierArgs` | `internal/adapters/inbound/mcp` | FuzzToolIdentifierArgs: ANY identifier string given to the two read tools returns a tool result and never a protocol error or an internal-error: either the seeded item (only for its exact id) or validation-failed / not-found. The  |
| `FuzzDecodeJSONAcceptsOnlyOneJSONValue` | `internal/adapters/inbound/http` | FuzzDecodeJSONAcceptsOnlyOneJSONValue: any request body either decodes or is rejected; an accepted body is exactly one JSON value (trailing data, including a stray closing bracket, is never accepted). |
| `FuzzContainsNULAgreesWithJSONStrings` | `internal/adapters/inbound/http` | FuzzContainsNULAgreesWithJSONStrings: containsNUL never panics on any bytes, and for a JSON string it agrees with the string itself (raw NUL byte or the \u0000 escape found; an escaped backslash followed by "u0000" is not a NUL). |
| `FuzzDecodeCursor` | `internal/adapters/inbound/http/page` | FuzzDecodeCursor: any string is either rejected with ErrInvalidCursor or decodes to a position with a non-empty id that re-encodes to a cursor decoding to the same position. |
| `FuzzLimitAndCursorQuery` | `internal/adapters/inbound/http/page` | FuzzLimitAndCursorQuery: any raw query string never panics the query readers, and Limit only ever returns a value inside 1..MaxLimit. |
| `FuzzConsumersOfferAvailabilityEventData` | `internal/adapters/inbound/kafka` | FuzzConsumersOfferAvailabilityEventData drives the real use cases (in-memory store, never-failing fakes) with a well-formed CloudEvent around ANY data payload: it never panics and the outcome is either handled (nil) or classified  |
| `FuzzConsumersOfferAvailabilityRawMessage` | `internal/adapters/inbound/kafka` | FuzzConsumersOfferAvailabilityRawMessage: any bytes on the topic never panic the consumer and are skipped (nil). |
| `FuzzIssueSingleLineNoOverflow` | `internal/domain/quote` | FuzzIssueSingleLineNoOverflow: whatever amounts, quantity and rate reach one priced line, Issue either refuses or quotes exactly what int64-safe big-integer arithmetic says, and never panics or wraps. |
| `FuzzDecodeAcceptsOnlyValidCloudEvents` | `internal/adapters/kafka/cloudevents` | ANY message value either decodes to a valid CloudEvents 1.0 event or is refused with an error wrapping `ErrNotCloudEvent` (the dead-letter classification); never panics; an accepted event re-encodes to the same id, source, type, subject and time. |

## Properties (pgregory.net/rapid)

| Test | Package | Property |
|---|---|---|
| `TestCursorRoundTripProp` | `internal/adapters/inbound/http/page` | TestCursorRoundTripProp: Decode(Encode(p)) == p for every position with a non-empty id. |
| `TestPagesConcatenateToTheFullListProp` | `internal/adapters/inbound/http/page` | TestPagesConcatenateToTheFullListProp: walking a keyset-ordered collection page by page returns every row once, in order, never more than `limit` per page, and ends on a page without a cursor. |
| `TestLimitProp` | `internal/adapters/inbound/http/page` | TestLimitProp: Limit accepts exactly the integers 1..MaxLimit and rejects everything else. |
| `TestChargeForIsTheTierChargeOrFreeOverThresholdProp` | `internal/domain/schedule` | TestChargeForIsTheTierChargeOrFreeOverThresholdProp: for every tier and goods amount the charge is the tier's charge, or zero once the goods reach a declared free-over threshold; it is always in the schedule currency, never negative,  |
| `TestPublishRefusesAnIncompleteScheduleProp` | `internal/domain/schedule` | TestPublishRefusesAnIncompleteScheduleProp: dropping a classic tier is ErrIncompleteChargeSchedule. |
| `TestPublishRefusesADuplicateTierProp` | `internal/domain/schedule` | TestPublishRefusesADuplicateTierProp: naming a tier twice is a validation error. |
| `TestPublishedScheduleKeepsSpeedOrderAndRoundTripsProp` | `internal/domain/schedule` | TestPublishedScheduleKeepsSpeedOrderAndRoundTripsProp: the four classic tiers come out in speed order and the schedule survives Snapshot/Restore unchanged. |
| `TestIssueArithmeticMatchesArbitraryPrecisionProp` | `internal/domain/quote` | TestIssueArithmeticMatchesArbitraryPrecisionProp: for every valid request, up to the documented maxima (100 lines of 1000 units at 1e9 minor units, 50 groups charged 1e9, 100% tax) the quote's line totals, delivery charges, tax (half- |
| `TestIssueTaxIsMonotoneInTheRateProp` | `internal/domain/quote` | TestIssueTaxIsMonotoneInTheRateProp: with everything else equal, a higher rate never lowers the tax or the total, and a zero rate quotes goods plus delivery exactly. |
| `TestIssueRefusesWhatTheCheckoutCouldNotFreezeProp` | `internal/domain/quote` | TestIssueRefusesWhatTheCheckoutCouldNotFreezeProp: any single defect in an otherwise valid request is refused with the matching error and nothing is quoted. |
| `TestExpireIsLegalOnlyOnceTheQuoteLapsedProp` | `internal/domain/quote` | TestExpireIsLegalOnlyOnceTheQuoteLapsedProp: Expire before expiresAt is an illegal transition that changes nothing; at or after it the quote becomes EXPIRED at version 2, a second Expire is a no-op, and ExpiredAt is monotone in time. |
| `TestItemPriceFollowsItsModelProp` | `internal/domain/itemprice` | TestItemPriceFollowsItsModelProp runs random command sequences (list price changes, sale windows scheduled in the past, present and future, cancellations, boundary re-evaluations, withdrawal, with the clock moving forward) against the |
| `TestScheduleSaleHoldsAtMostMaxSalesLiveWindowsProp` | `internal/domain/itemprice` | TestScheduleSaleHoldsAtMostMaxSalesLiveWindowsProp: after MaxSales back-to-back windows, one more is refused whatever its position; once the clock passes the first ones they stop counting and the item accepts new windows again. |
| `TestPublishAcceptsExactlyTheWellFormedDisjointBandsProp` | `internal/domain/tax` | TestPublishAcceptsExactlyTheWellFormedDisjointBandsProp: a table is published iff every band is a valid ascending prefix pair with a rate in 0..10000 and no two bands share a prefix; the published bands are the input sorted, RateFor a |
| `TestPublishVersionMustStrictlyIncreaseProp` | `internal/domain/tax` | TestPublishVersionMustStrictlyIncreaseProp: for a valid table, version v over the current c is accepted iff 1 <= v <= MaxInt32 and v > c, and an out-of-range version is a validation error, a stale one non-increasing. |
| `TestValidPrefixIsThreeUpperCaseLettersOrDigitsProp` | `internal/domain/tax` | TestValidPrefixIsThreeUpperCaseLettersOrDigitsProp checks the prefix grammar on arbitrary strings. |
| `TestValidIDMatchesItsDocumentedGrammarProp` | `internal/domain/shared` | TestValidIDMatchesItsDocumentedGrammarProp: ValidID accepts exactly 1..64 characters of A-Za-z0-9._:- starting with a letter or digit. |
| `TestValidCurrencyMatchesItsDocumentedGrammarProp` | `internal/domain/shared` | TestValidCurrencyMatchesItsDocumentedGrammarProp: exactly three upper-case ASCII letters. |
| `TestMoneyCheckClassifiesEveryAmountProp` | `internal/domain/shared` | TestMoneyCheckClassifiesEveryAmountProp: Check names a negative amount first, then a foreign currency, then an amount above MaxMinor, and accepts exactly 0..MaxMinor in the configured currency (no int64 edge slips through). |
| `TestUTCNormalisesToTheStoredInstantProp` | `internal/domain/shared` | TestUTCNormalisesToTheStoredInstantProp: UTC is idempotent, lands in UTC at microsecond precision, never moves the instant forward or by a microsecond or more, and keeps the zero time zero. |
| `TestTierValidIsExactlyTheFiveNamesProp` | `internal/domain/shared` | TestTierValidIsExactlyTheFiveNamesProp: Valid holds for the five documented tiers only, and Tiers lists the four classic ones (never CONSOLIDATED) without duplicates. |
| `TestNewDecodeRoundTripProp` | `internal/adapters/kafka/cloudevents` | Decode(New(spec)) carries the id, source `/retailnetwork/pricing`, type `com.retailnetwork.storefront.pricing.<entity>.<Event>`, the stream's dataschema URN (v1 when none given), the subject, the instant (UTC on the wire) and the data; an empty subject is refused. |
| `TestEncodeIsTheContractEnvelopeProp` | `internal/adapters/outbound/kafka` | A batch of the five published events encodes, in order, to one message each with the contract's type, subject, Kafka key, topic (`PriceQuoteIssued` on analytics) and dataschema; outbox columns agree with the decoded envelope; ids are distinct. |

The model-based tests are listed in the next section.

## Model-based coverage

Wave 2 of the fleet rule: every stateful aggregate has a model-based test (independent model, one action per command
including the ILLEGAL ones, postconditions on every return value, error and event, an invariant action with
`Restore(Snapshot(x)) == x`, and a `...PropCoverage` twin that fails unless every action ran, every documented refusal
was drawn and every non-initial state was reached at rapid's default 100 checks).

| Package | Class | Test | What the model holds / covers |
|---|---|---|---|
| `internal/domain/itemprice` | A (ItemPrice: SetListPrice, ScheduleSale, CancelSale, WithdrawPrice, Reevaluate) | `TestItemPriceFollowsItsModelProp` + `TestItemPriceModelPropCoverage` (wave-1 model, upgraded) | list price, held windows, version, evaluatedAt, last published view. Upgraded: the exact refusal (first rule that applies, `errors.Is`) instead of "any of", every event compared whole (`reflect.DeepEqual` against an event built from the model, subject a literal), `ItemPriceWithdrawn` time checked, faults injected one at a time into otherwise valid commands, boundary-anchored draws (list equal to a held sale, a window touching or starting inside a live one, Reevaluate at the next boundary), coverage twin over 26 outcomes and AT_LIST / ON_SALE / WITHDRAWN. |
| `internal/domain/quote` | A (PriceQuote: Issue, Expire, ExpiredAt) | `TestQuoteModelProp` + `TestQuoteModelPropCoverage` (new) | quotes issued with the clock moving (and landing on / 1 µs before expiresAt); the model prices goods, free-over delivery and half-up tax on its own; 12 injected defects each with its documented error; Expire illegal before expiresAt, legal at it, a no-op once EXPIRED; version 1 then 2; `PriceQuoteIssued` compared whole; states NONE / ISSUED / LAPSED / EXPIRED. |
| `internal/domain/schedule` | A (DeliveryChargeSchedule: Publish chain, Supersede, ChargeFor) | `TestChargeScheduleChainModelProp` + `...PropCoverage` (new) | the publication chain as the use case runs it (Publish against the CURRENT version, then Supersede the previous one) plus direct Supersede; refusal order id -> version range -> tier rows (8 faults) -> stale version; tiers in speed order, `DeliveryChargeScheduleChanged` whole; ChargeFor around both free-over thresholds, undeclared CONSOLIDATED free, unknown tier refused; at most one CURRENT; states NONE / CURRENT / CHAIN / NO_CURRENT. |
| `internal/domain/tax` | A (TaxTable: Publish chain, Supersede, RateFor) | `TestTaxTableChainModelProp` + `...PropCoverage` (new) | same chain shape; refusal order id -> version range -> bands (8 faults incl. inclusive touching ends) -> stale; bands sorted by the model; RateFor against a linear scan on every band end and gap; states NONE / CURRENT / CHAIN / NO_CURRENT. |
| `internal/domain/shared` | B (Money, ID, currency, Tier, UTC value objects) | wave-1 properties (`TestMoneyCheckClassifiesEveryAmountProp`, ...) | invariants and reference grammars; no command methods, no model needed. |
| `internal/application/usecases` | A (main use-case service) | `TestPricingServiceModelProp` + `...PropCoverage` (new) | the 12 use cases over the in-memory adapters (catalogue events with redelivered CloudEvents ids, create / set list with ExpectedVersion / schedule / cancel / withdraw, schedule and tax publication, quotes, ExpireQuotes, PublishBoundaries, clock). Predicts every refusal, the stored item prices and catalogue view, the quote totals, and the CloudEvents on the wire (type, subject, count, decoded from the real `kafka.Encoder` bytes); a redelivered event id publishes and changes nothing; server-minted ids are asserted fresh, not modelled as counters. A warm-up through the checked commands (two catalogue events, then in 3 of 4 runs schedule, tax table, a price and a sale) reaches the deep states; the coverage twin pools 4 runs (35 outcomes, 6 states). |
| `internal/adapters/inbound/http` | Idempotency-Key replay (ADR 0008 / 0011) | `TestIdempotencyKeyReplayModelProp` + `...PropCoverage` (new) | the real router over the memory store and idempotency store, keys drawn from a small pool, plus a client-retry action: a stored answer (2xx, FINAL) replays byte for byte with `Idempotency-Replayed: true` and publishes nothing; the same key with another request is 409 `idempotency-key-reused`; a RETRYABLE refusal (unknown-catalog-item, concurrent-update, validation-failed) is not stored, so the same key runs again; a missing key is 400. The model states each problem's class from ADR 0011, not from the catalogue. |
| `internal/adapters/kafka/cloudevents` | D (untrusted bytes) | `FuzzDecodeAcceptsOnlyValidCloudEvents`, `TestNewDecodeRoundTripProp` (new) | see the tables above. |
| `internal/adapters/outbound/kafka` | B (encoder) | `TestEncodeIsTheContractEnvelopeProp` (new) | see the tables above. |

Hand mutations (inverted guards, run with `go test -overlay`, worktree untouched): 25 mutants over the domain, the use
cases, the memory adapter, the Idempotency-Key middleware, the CloudEvents helper and the encoder; every one was killed
by its property with a shrunk counterexample, except `SetTime(s.Time.UTC())` -> `SetTime(s.Time)`, which is equivalent
(the CloudEvents SDK writes the time in UTC itself).

The 18 wave-1 rapid tests whose names lacked `Prop` (so `make prop` ran them at 100 checks only, never 1000) were
renamed with a `Prop` suffix; no property changed.

## Not covered, and why

- Consumers and adapters not listed above have example and BDD tests only (the Kafka consumer has its fuzz targets).
- `internal/application/views` (pure mapping of aggregates to read DTOs) and `ports` / `outbox` / `idempotency` (types only): class E, nothing to specify beyond what the use-case model already checks through them.
- Projector replay and database-backed behaviour: integration tests (testcontainers) cover them.
- MCP tool arguments are decoded and schema-validated by the go-sdk, not by this repo: `FuzzToolIdentifierArgs` covers the handler end to end (in-memory client/server session), the typed inputs are single strings.
- The REST write handlers (`POST /item-prices`, schedules, tax tables, quotes) share `decodeJSON`, covered by `FuzzDecodeJSONAcceptsOnlyOneJSONValue`; their field-level validation is the domain's, covered by the properties above.

## Findings

- `decodeJSON` (http) and `decodeStrict` (a2a) used `dec.More()` to reject trailing data; it is false before a closing bracket, so `{}}` and `{}]` were accepted. Fixed (second token must be EOF) in its own commit; the decoder fuzz targets pin it.
- Wave 2: 18 of the 20 wave-1 rapid tests had no `Prop` in their name, so `make prop` / the CI `prop-fuzz` job (`-run Prop`, 1000 checks) never ran them; they only ran at 100 checks under `go test`. Renamed (tests only). No production defect was found by the wave-2 model tests.

## Observations (behaviour kept as is; not changed by this PR)

- **`itemprice.Create` with a list price of 0 raises no `ItemPriceChanged`.** The published view starts as the zero `View`, and a free item (list 0, effective 0, no sale) equals it, so `settle` raises nothing: consumers are never told the item is priced. 0 is accepted by `Money.Check`. Changing it would alter the event contract, so the model test follows the documented rule ("an event exactly when the published view differs") and this is reported rather than fixed.
- **A sale window that already ended still blocks `SetListPrice` until the next `ScheduleSale` prunes it.** `checkList` compares the new list price with every held window, live or not, so lowering the list to or below an ended sale's price is refused with `ErrSaleNotBelowList`. The model keeps the held-window semantics.
- **`Reevaluate` / any accepted command bumps the aggregate version even when it raises no event** (a repeated `Reevaluate` for the same instant raises nothing but still moves the version by one). The model asserts exactly that.
- **Kafka consumer:** with never-failing fakes every offer-availability outcome is nil or the poison classification (`ErrPoison`); no retryable error is reachable from message content.
- **MCP / A2A:** both read surfaces answer any identifier or argument bytes with a structured refusal (`validation-failed` / `not-found`, 400 / 404); no 500 is reachable from client input with healthy dependencies.

- cloudevents.Decode tolerates member order and numbers beyond float64 inside `data` (harness-template decision 0003): the SDK failed the envelope, dropped the members after `data` or cut `data` short, so a valid event was rejected as not-a-CloudEvent. `cloudevents_order_test.go` pins it.
