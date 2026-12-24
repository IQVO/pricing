# Mutation testing (gremlins v0.6.0)

## Gate on every PR (wave 2, measured 2026-12-19)

The `mutation-fast` CI job and `make mutation` already loop gremlins over EVERY package under `internal/domain/`
(`for pkg in ./internal/domain/*/; do gremlins unleash "${pkg%/}" || exit 1; done`, job timeout 30 minutes), so every
class-A aggregate (itemprice, quote, schedule, tax) plus `shared` is mutated on each PR and a new domain package is
gated the moment it exists. Wave 2 left `ci.yml` and the Makefile unchanged. The thresholds in `.gremlins.yaml` are
plain numbers (efficacy 95, mutant coverage 99) and were not changed.

Measured with a private `GOCACHE`, `go clean -testcache` first, `.gremlins.yaml` settings, one package at a time.
Before = origin/develop; after = this branch (new model-based tests for quote, schedule and tax, the upgraded
itemprice model, coverage twins).

| Package | Before: killed / lived / not covered | Before: efficacy, mutator coverage | After: killed / lived / not covered | After: efficacy, mutator coverage | Gate (95 / 99) |
| --- | --- | --- | --- | --- | --- |
| itemprice | 41 / 2 / 0 | 95.35%, 100% | 41 / 2 / 0 | 95.35%, 100% | pass |
| quote | 87 / 0 / 0 | 100%, 100% | 87 / 0 / 0 | 100%, 100% | pass |
| schedule | 22 / 0 / 0 | 100%, 100% | 22 / 0 / 0 | 100%, 100% | pass |
| shared | 43 / 0 / 0 | 100%, 100% | 43 / 0 / 0 | 100%, 100% | pass |
| tax | 55 / 2 / 0 | 96.49%, 100% | 55 / 2 / 0 | 96.49%, 100% | pass |

The scores did not move because the only survivors are the four equivalent mutants below: the domain's example and
wave-1 tests already killed every killable gremlins mutant. The wave-2 model tests were checked with hand mutations
instead (inverted guards gremlins does not generate; see PBT.md "Model-based coverage"): every one was killed.
No package is left out of the PR loop.

## Equivalent mutants (gremlins v0.6.0, `make mutation`, first measured 2026-11-15, unchanged 2026-12-19)

These mutants survive because the mutation does not change any observable
behaviour. They are not silenced in `.gremlins.yaml`; the efficacy gate (95)
sits just below the lowest package that carries them.

| Package | File:line | Mutator | Why it is equivalent |
| --- | --- | --- | --- |
| itemprice | `itemprice.go:155:44` (`effective`) | CONDITIONALS_BOUNDARY (`<` to `<=`) | A sale price is always strictly below the list price (`ScheduleSale`, `SetListPrice` and `Restore` refuse `>=`) and windows never overlap, so the comparison against `best` never sees equal amounts. |
| itemprice | `itemprice.go:165:44` (`saleEnd`) | CONDITIONALS_BOUNDARY (`<` to `<=`) | Same invariant: no active sale has a price equal to the list price. |
| tax | `tax.go:152:25` (`orderBands` sort comparator) | CONDITIONALS_BOUNDARY (`>` to `>=`) | For equal starts the comparator returns 1 instead of 0; `slices.SortFunc` only tests `cmp < 0`, so the order is the same. |
| tax | `tax.go:152:25` (`orderBands` sort comparator) | CONDITIONALS_NEGATION (`>` to `<=`) | Same: it turns the `0` result for equal starts into `1`, and a non-negative result never moves an element. |
