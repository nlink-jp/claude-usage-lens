# AGENTS.md — claude-usage-lens

## What this is

A util-series CLI that parses **Claude Code** and **Claude Cowork** local session
logs to collect token usage and compute an API **list-price-equivalent** cost,
accumulate it in a durable SQLite store, and report it by day / session / project
/ model. Personal-local scope first; designed for a future Wails GUI to reuse the
same core.

Current state: **Phase 2 complete** — every CLI command works end-to-end:
`ingest`, `reprice`, `report` (period analysis), `sessions`, `calibrate` /
`limits` (real-quota calibration, ADR-0001), `models`, `verify`, `doctor`,
`watch` (poll + incremental ingest, live deltas), `daemon` (macOS launchd), `mcp`
(read-only MCP server, ADR-0002). All
core packages tested. Phase 3 (GUI) shipped as the separate
`claude-usage-lens-gui` (native SwiftUI, not Wails).

`watch` uses polling (not fsnotify) — simpler and robust against deep,
dynamically-created session trees; no new dependency. Scheduler code is per-OS
behind build tags (`core/platform/scheduler_{darwin,other}.go`); only darwin is
implemented (launchd) — Windows/Linux return ErrDaemonUnsupported by design.

## Build & test

```sh
make build      # → dist/claude-usage-lens  (NEVER `go build` directly)
make test       # go test ./...
make test-linux # same suite on Linux (container)
make vet        # go vet on host + GOOS=windows + GOOS=linux
make build-all  # cross-compile all platforms, CGO-free
make vuln            # govulncheck over the build; `make package` runs it first and stops on a finding
make verify-release  # gate: notarized, fresh, runs at this version, clean linux archives (run before upload)
```

Go 1.26+. No CGO, no external services, no network at runtime.

## Structure

```
main.go                 thin entry → cmd.Execute
cmd/                    stdlib-flag CLI dispatch; doctor implemented, rest stubbed
core/                   reusable, OS-neutral core (imported by CLI and future GUI)
  model/                types + ErrNotImplemented
  config/               optional config.toml: [sources] + [pricing.models] [tested]
  pricing/             rate table + tier/cache multipliers (self-contained)
  cost/                 pure cost engine  [tested]
  collect/              ParseFile/ParseFrom, Discover, Dedup, 429 limit events [tested]
  ingest/               collect → dedup → price → store orchestration
  aggregate/            group-by roll-up + sort/summary [tested]
  limits/               calibration math: window cadence, cap derivation [tested]
  store/                SQLite persistence (modernc.org/sqlite) [tested]
  audit/                parse Cowork audit.jsonl ground-truth cost [tested]
  calendar/             DayStart: a date's first instant, also where the clocks skip its midnight [tested]
  query/                what a question selects and computes: range parsing, filters,
                        period comparison, weekly limits — shared by CLI and MCP [tested]
  platform/             build-tagged OS paths: paths_{darwin,windows,linux}.go [tested]
internal/mcpserver/     the MCP tools: argument reading, answer shapes, error codes,
                        usage.md (the manual get_usage returns) [tested]
docs/{en,ja}/           RFP (canonical design)
docs/{en,ja}/adr/       ADRs (0001 = real-quota calibration, 0002 = MCP server)
```

## Conventions & deliberate choices (gotchas)

- **`core/` is top-level, not `internal/`** (diverges from gem-summary). Deliberate:
  the RFP requires the collection core be importable by a future GUI. Keep it
  dependency-light and OS-neutral.
- **Pure-Go SQLite (modernc.org/sqlite), NOT mattn/go-sqlite3.** Unlike
  `json-to-sqlite` (CGO, needs Podman to cross-compile), this tool must cross-build
  CGO-free for Windows/Linux. Do not introduce CGO.
- **Path handling is OS-neutral.** Always use `path/filepath` (never hardcode `/`).
  Source roots come only from `core/platform`. Never decode the `<encoded-cwd>`
  directory name — use the in-record `cwd`/`sessionId` fields (OS-independent).
- **Dedup by `message.id`** globally — session resume/fork duplicates the same
  assistant messages across files. The store's `usage_records.message_id` is the
  PRIMARY KEY (idempotent upsert). Never double-count the `iterations[]` array.
- **`<synthetic>` model is free** — excluded from the rate table → zero cost.
- **Cache tiers matter**: `ephemeral_1h` vs `ephemeral_5m` have different
  multipliers; `cache_read` ≠ `cache_creation`. Service tier (batch) scales the total.
- **Costs are notional** (API list-price equivalent), not a real bill. Say so in UI.
- **Dual cost source by origin** (see `core/ingest`): `code` is transcript-computed
  (notional, ~5% — omits internal helper calls, may over-count replays); `cowork` is
  taken from `audit.jsonl` (`ParseRecords`, exact). Don't "unify" them — the audit is
  the right source for cowork, our table for code. Changing this needs a `usage.db`
  rebuild (old transcript-based cowork rows would double-count new audit rows).
- **Durability**: `ingest` must never delete store rows when a source file
  disappears (Claude Code auto-deletes old sessions — that's the data-loss we guard).
- **Windows/Linux are experimental** — paths inferred, unverified on real hardware.
  Overridable via `[sources]` / `--code-root` / `--cowork-root`; `doctor` verifies resolution.
- **Prices are not hardcoded from memory** — fetch current published prices (see
  `/claude-api`) when populating `pricing.Default()`.
- **Config: never document a setting nothing reads.** `[sources]` and
  `[pricing.models]` were documented in `config.example.toml` and both READMEs for
  a long time before `core/config` existed, so users could write a config file
  that did nothing. If you add a knob to `config.example.toml`, add the field, the
  merge rule, and a test in the same commit. Corollaries baked into the loader:
  rate-override fields are `*float64` so a partial override inherits instead of
  zeroing (a plain float would silently blank the cache multipliers), unknown TOML
  keys are a hard error, and `doctor` reports whether the file loaded plus which
  values it changed. Deviations from the RFP, deliberate: the flags are
  `--code-root` / `--cowork-root` (one `--source-root` cannot address two distinct
  roots), and **env-var overrides are not implemented** — flags plus the file
  cover the safety-valve need, so a third precedence layer has no current use case.
- **A model missing from the table costs $0, silently** — that is intended for
  `<synthetic>` and a bug for everything else (it is how `claude-opus-5` reported
  $0 in 2026-07, `claude-fable-5-1` in 2026-09, and `claude-opus-5-5` three
  weeks later; `claude-sonnet-5-5` and `claude-haiku-5-5` were caught before their first turn; `claude-fable-5-2` and `claude-opus-5-6` were not). Three guards exist, keep
  them working: `ingest`/`reprice` warn about billable models absent from the
  table; `report --summary` counts stored `code` rows that carry tokens at $0
  (`unpriced_records` / `unpriced_models`, derived from the rows alone with no
  rate table, so it also flags "priced now, not yet repriced" — and, by the
  same token, a model a user deliberately prices at $0 in config, accepted;
  the GUI badges it — part of the JSON contract, change in lockstep); and **`reprice`**
  recomputes stored `code` rows from their token columns. Adding a model is
  therefore a two-step fix — update `pricing.Default()`, then `reprice` —
  because ingest is incremental and never re-reads already-consumed bytes.
  `reprice` must never touch `cowork` rows.
- **The cache-read multiplier is per model, not a constant.** Claude Fable /
  Mythos 5.2 and 5.1 charge cache reads at 0.025× ($0.20/MTok on 5.2's $8 base,
  $0.25/MTok on 5.1's $10) and Claude Opus 5.6 /
  5.5 and Sonnet 5.6 / 5.5 at 0.05× ($0.20 / $0.10 per MTok); every other model is 0.1×. These are the pricing page's
  footnoted exceptions, and they matter more than the base price: cache reads
  are ~70% of a Fable session's notional cost on real data, so copying Fable
  5's entry would overstate Fable 5.1 by ~2×. `rates()` bakes the standard set
  and `withCacheRead` overrides it; the guards are
  `TestComputeRecord_Fable51CacheRead`, `TestComputeRecord_Fable52`, `TestComputeRecord_Opus55` and
  `TestComputeRecord_OpusSonnet56`. Re-check
  the footnote when a new model lands — do not assume 0.1×, and derive the
  multiplier as cache-read price ÷ input price rather than matching dollar
  figures (`TestComputeRecord_Sonnet55` pins the row in dollars). Re-check the
  *existing* rows too: Sonnet 5.5 was listed at the standard 0.1× ($0.20) on
  2026-09-29 and at 0.05× ($0.10) on 2026-10-14 — a published price can change
  after the model ships.
- **Long context is a price tier on one model** — Claude Haiku 5.5 bills
  $0.10/$0.50 up to 100,000 prompt tokens and $0.50/$2.50 over it; the page
  lists one pair for every other model (it states flat 1M pricing only for 4.6+
  models — older ones are flat by omission). Prompt length is `Usage.PromptTokens()` = input + cache reads +
  cache writes (output excluded), compared with `>` (exactly 100,000 is the
  lower tier), and is judged per record: a transcript record's top-level
  `usage` is one request, never a sum — measured 2026-10-14 on 120,586 records
  carrying `iterations[]`, the top level equalled the last iteration in every
  one (two iterations only on a model fallback; no Claude Code record carried
  server-tool use). `Rates.Base(speed, prompt)`
  picks the pair; fast wins over long (fast covers the full window), and the
  cache multipliers apply on top. A threshold without long prices is not a
  tier (`HasLongContext`), so it can never bill a long prompt at $0.
- **Fast mode is a price tier, not a model** — `speed: "fast"` bills $10/$50 on
  Opus 5 / 4.8, $8/$40 on Opus 5.6 / 5.5 and $16/$80 on Fable 5.2 / Mythos 5.2 (the
  first Fable-tier model with one), and nowhere else. The fast pair is per
  model (`withFast(r, in, out)`), not a shared constant. `Rates.Base(speed, prompt)`
  picks the pair and the cache multipliers apply on top of it, so a fast cache read is the model's read multiplier × the *fast* input price. A
  fast-flagged record on a model with no fast tier falls back to standard, which
  is what the API does too (Opus 4.6 serves the request at standard rates; Opus
  4.7 rejects it). Batch and fast are mutually exclusive at the API level, so
  those two multipliers never stack. Opus 4.8's
  pair is no longer on the page (checked 2026-12-22) and stays on purpose:
  `reprice` recomputes old rows from this table, so dropping a withdrawn price
  would halve the fast turns recorded while it was offered.
- **Schema changes need a `migrate` entry, not just a `schema` edit** —
  `CREATE TABLE IF NOT EXISTS` leaves an existing store alone, so a new column
  must also go in `store.addedColumns` (idempotent `ALTER TABLE`, run on every
  `Open`). Reads of a migrated column need `COALESCE`, since old rows are NULL.
  A migration cannot backfill from the transcripts: ingest is incremental and the
  bytes are already consumed. `speed` is the worked example. (Whole new *tables*
  — `limit_events`, `calibrations` — are fine in `schema` alone: IF NOT EXISTS
  creates them on an old store.)
- **The real quota is not collectable; only calibratable (ADR-0001).** No local
  file carries utilization/reset state, and the OAuth `/api/oauth/usage`
  endpoint is rejected (private, unstable, aggressively rate-limited). Do not
  reintroduce it. `calibrate` stores the user's official `/usage` reading;
  `limits` derives caps at query time (`consumption ÷ %` on both bases) so
  `reprice`/late ingest refine them. Caps are *local-visible* — claude.ai usage
  is absorbed by the calibration as long as the mix is stable. 429 events from
  transcripts land in `limit_events` with the `rateLimits` payload verbatim;
  the payload has never been observed populated, so interpret nothing from it.
  `limits --json` (`calibrated: false` ⇒ fall back) is the GUI's contract —
  change it in lockstep with `claude-usage-lens-gui`.

- **A question is answered in `core/query`, once (ADR-0002 §7).** The CLI and the
  MCP server both call it. Put no filter, range rule or sum in `cmd` or
  `internal/mcpserver`: that is how the two start to disagree. The CLI's `--json`
  is the GUI's contract and does not follow the MCP answers, or they it.
- **`mcp` only reads.** `store.View` opens the store without creating or changing
  a file (`mode=ro` with a `-wal`, `immutable=1` without, then a second look that
  rereads if the file changed). Never use `store.Open` there: it creates the
  directory, migrates and changes modes. A new column the answers need goes into
  `view.go`'s `requiredColumns`, so that an old store says `store_outdated`.
- **Only a run over both sources that did not fail writes `finished_at` in
  `ingest_runs`.** Anything else would claim the store is current when it is not.
  Freshness also takes the times of the offsets and the rows, because a GUI may
  bundle an older CLI that does not write the table. So a write that stamps one of
  those must carry `markStored` in its transaction: that tells this build's own
  rows, which prove nothing, from an older build's.
- **A source root that exists and cannot be read is an error**
  (`collect.WalkRoot`), a missing one is not, and a symlinked one is entered.

## Testing strategy

- Unit tests use synthetic fixtures / rates (PII-free, Secret-Scanning-safe).
- The RFP's "validation harness" shipped instead as the **`verify` command**
  (reusable, commits no real data): it cross-checks computed cost against Cowork
  `audit.jsonl` `total_cost_usd` on the user's own machine. Aggregate agrees
  within ~5% on the author's data — outlier sessions are follow-up targets.

## Design reference

- [docs/ja/claude-usage-lens-rfp.ja.md](docs/ja/claude-usage-lens-rfp.ja.md) (primary)
- [docs/en/claude-usage-lens-rfp.md](docs/en/claude-usage-lens-rfp.md)
