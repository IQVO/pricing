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

## Properties (pgregory.net/rapid)

| Test | Package | Property |
|---|---|---|
| `TestCursorRoundTripProp` | `internal/adapters/inbound/http/page` | TestCursorRoundTripProp: Decode(Encode(p)) == p for every position with a non-empty id. |
| `TestPagesConcatenateToTheFullListProp` | `internal/adapters/inbound/http/page` | TestPagesConcatenateToTheFullListProp: walking a keyset-ordered collection page by page returns every row once, in order, never more than `limit` per page, and ends on a page without a cursor. |
| `TestLimitProp` | `internal/adapters/inbound/http/page` | TestLimitProp: Limit accepts exactly the integers 1..MaxLimit and rejects everything else. |
| `TestChargeForIsTheTierChargeOrFreeOverThreshold` | `internal/domain/schedule` | TestChargeForIsTheTierChargeOrFreeOverThreshold: for every tier and goods amount the charge is the tier's charge, or zero once the goods reach a declared free-over threshold; it is always in the schedule currency, never negative,  |
| `TestPublishRefusesAnIncompleteSchedule` | `internal/domain/schedule` | TestPublishRefusesAnIncompleteSchedule: dropping a classic tier is ErrIncompleteChargeSchedule. |
| `TestPublishRefusesADuplicateTier` | `internal/domain/schedule` | TestPublishRefusesADuplicateTier: naming a tier twice is a validation error. |
| `TestPublishedScheduleKeepsSpeedOrderAndRoundTrips` | `internal/domain/schedule` | TestPublishedScheduleKeepsSpeedOrderAndRoundTrips: the four classic tiers come out in speed order and the schedule survives Snapshot/Restore unchanged. |
| `TestIssueArithmeticMatchesArbitraryPrecision` | `internal/domain/quote` | TestIssueArithmeticMatchesArbitraryPrecision: for every valid request, up to the documented maxima (100 lines of 1000 units at 1e9 minor units, 50 groups charged 1e9, 100% tax) the quote's line totals, delivery charges, tax (half- |
| `TestIssueTaxIsMonotoneInTheRate` | `internal/domain/quote` | TestIssueTaxIsMonotoneInTheRate: with everything else equal, a higher rate never lowers the tax or the total, and a zero rate quotes goods plus delivery exactly. |
| `TestIssueRefusesWhatTheCheckoutCouldNotFreeze` | `internal/domain/quote` | TestIssueRefusesWhatTheCheckoutCouldNotFreeze: any single defect in an otherwise valid request is refused with the matching error and nothing is quoted. |
| `TestExpireIsLegalOnlyOnceTheQuoteLapsed` | `internal/domain/quote` | TestExpireIsLegalOnlyOnceTheQuoteLapsed: Expire before expiresAt is an illegal transition that changes nothing; at or after it the quote becomes EXPIRED at version 2, a second Expire is a no-op, and ExpiredAt is monotone in time. |
| `TestItemPriceFollowsItsModel` | `internal/domain/itemprice` | TestItemPriceFollowsItsModel runs random command sequences (list price changes, sale windows scheduled in the past, present and future, cancellations, boundary re-evaluations, withdrawal, with the clock moving forward) against the |
| `TestScheduleSaleHoldsAtMostMaxSalesLiveWindows` | `internal/domain/itemprice` | TestScheduleSaleHoldsAtMostMaxSalesLiveWindows: after MaxSales back-to-back windows, one more is refused whatever its position; once the clock passes the first ones they stop counting and the item accepts new windows again. |
| `TestPublishAcceptsExactlyTheWellFormedDisjointBands` | `internal/domain/tax` | TestPublishAcceptsExactlyTheWellFormedDisjointBands: a table is published iff every band is a valid ascending prefix pair with a rate in 0..10000 and no two bands share a prefix; the published bands are the input sorted, RateFor a |
| `TestPublishVersionMustStrictlyIncrease` | `internal/domain/tax` | TestPublishVersionMustStrictlyIncrease: for a valid table, version v over the current c is accepted iff 1 <= v <= MaxInt32 and v > c, and an out-of-range version is a validation error, a stale one non-increasing. |
| `TestValidPrefixIsThreeUpperCaseLettersOrDigits` | `internal/domain/tax` | TestValidPrefixIsThreeUpperCaseLettersOrDigits checks the prefix grammar on arbitrary strings. |
| `TestValidIDMatchesItsDocumentedGrammar` | `internal/domain/shared` | TestValidIDMatchesItsDocumentedGrammar: ValidID accepts exactly 1..64 characters of A-Za-z0-9._:- starting with a letter or digit. |
| `TestValidCurrencyMatchesItsDocumentedGrammar` | `internal/domain/shared` | TestValidCurrencyMatchesItsDocumentedGrammar: exactly three upper-case ASCII letters. |
| `TestMoneyCheckClassifiesEveryAmount` | `internal/domain/shared` | TestMoneyCheckClassifiesEveryAmount: Check names a negative amount first, then a foreign currency, then an amount above MaxMinor, and accepts exactly 0..MaxMinor in the configured currency (no int64 edge slips through). |
| `TestUTCNormalisesToTheStoredInstant` | `internal/domain/shared` | TestUTCNormalisesToTheStoredInstant: UTC is idempotent, lands in UTC at microsecond precision, never moves the instant forward or by a microsecond or more, and keeps the zero time zero. |
| `TestTierValidIsExactlyTheFiveNames` | `internal/domain/shared` | TestTierValidIsExactlyTheFiveNames: Valid holds for the five documented tiers only, and Tiers lists the four classic ones (never CONSOLIDATED) without duplicates. |

## Not covered, and why

- Aggregates and consumers not listed above have example and BDD tests only; they are the next targets.
- Projector replay and database-backed behaviour: integration tests (testcontainers) cover them.
- MCP tool arguments are decoded and schema-validated by the go-sdk, not by this repo: `FuzzToolIdentifierArgs` covers the handler end to end (in-memory client/server session), the typed inputs are single strings.
- The REST write handlers (`POST /item-prices`, schedules, tax tables, quotes) share `decodeJSON`, covered by `FuzzDecodeJSONAcceptsOnlyOneJSONValue`; their field-level validation is the domain's, covered by the properties above.

## Findings

- `decodeJSON` (http) and `decodeStrict` (a2a) used `dec.More()` to reject trailing data; it is false before a closing bracket, so `{}}` and `{}]` were accepted. Fixed (second token must be EOF) in its own commit; the decoder fuzz targets pin it.

## Observations (behaviour kept as is; not changed by this PR)

- **`itemprice.Create` with a list price of 0 raises no `ItemPriceChanged`.** The published view starts as the zero `View`, and a free item (list 0, effective 0, no sale) equals it, so `settle` raises nothing: consumers are never told the item is priced. 0 is accepted by `Money.Check`. Changing it would alter the event contract, so the model test follows the documented rule ("an event exactly when the published view differs") and this is reported rather than fixed.
- **A sale window that already ended still blocks `SetListPrice` until the next `ScheduleSale` prunes it.** `checkList` compares the new list price with every held window, live or not, so lowering the list to or below an ended sale's price is refused with `ErrSaleNotBelowList`. The model keeps the held-window semantics.
- **`Reevaluate` / any accepted command bumps the aggregate version even when it raises no event** (a repeated `Reevaluate` for the same instant raises nothing but still moves the version by one). The model asserts exactly that.
- **Kafka consumer:** with never-failing fakes every offer-availability outcome is nil or the poison classification (`ErrPoison`); no retryable error is reachable from message content.
- **MCP / A2A:** both read surfaces answer any identifier or argument bytes with a structured refusal (`validation-failed` / `not-found`, 400 / 404); no 500 is reachable from client input with healthy dependencies.
