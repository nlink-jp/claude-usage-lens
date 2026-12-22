# Changelog

All notable changes to this project are documented here.
The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

## [0.10.1] - 2026-12-22

### Fixed

- **`claude-opus-5-6` and `claude-sonnet-5-6` were priced at $0.** Claude Opus
  5.6 and Claude Sonnet 5.6 were absent from the rate table, so their turns were
  stored at $0 — the gap each new model has opened. They carry the prices of
  Opus 5.5 and Sonnet 5.5: **$4 / $20** and **$2 / $10** per 1M tokens, cache
  writes at the standard multipliers and cache reads at the footnoted **0.05×**
  ($0.20 and $0.10 / MTok). Opus 5.6 has the same **$8 / $40** fast tier;
  Sonnet 5.6 has none. Run `claude-usage-lens reprice` once after upgrading to
  recompute the rows already stored at $0.

### Changed

- Every other row was re-checked against the pricing page and is unchanged
  (`models` footer: 2026-12-22). The page no longer lists fast mode for Opus
  4.8; its $10 / $50 stays in the table for the turns already recorded.

## [0.10.0] - 2026-12-17

### Added

- **`claude-usage-lens mcp`** — a read-only MCP server over stdio, so an agent
  can read the stored usage: `get_summary`, `get_report` (a page at a time),
  `get_limits` and the manual `get_usage` (ADR-0002). It never ingests or writes,
  and works where nothing can be written. Answers carry project paths and
  session ids to the provider of the agent's model; see the README.
- Each `ingest` over both sources is recorded in the store (one-row table
  `ingest_runs`), also when nothing was new, so that an answer can tell "nothing
  was used" from "nothing was ingested". The table is created by itself.

### Fixed

- **A date whose midnight the clocks skip (Chile, Cuba, Egypt) was read as 23:00
  of the day before.** `--since`, `--until` and `today` then took in an hour of
  the previous day or left out the last hour of their own, and `--dense` began a
  day early or lost its last day. A date now begins at the clock change.
- Opening the store while another process read it did not wait for the lock, and
  `ingest` could fail with `database is locked`. It now waits up to 5 seconds.
- `report --dense --group-by day` never ended over a date the time zone left out
  (Samoa, 30 December 2011).
- `doctor` called a source directory it could not read `[ok]` with 0 entries. It
  now says `[ERROR]` and why.
- `--dense` by the hour could lose the last hour where the clocks change by half
  an hour (Lord Howe Island).
- `--since=-5d` was read as five days in the future, so `report` printed an
  empty result and exited 0. A negative relative range, or one over a century,
  is now an error — in `calibrate add --resets-at` and `--at` too.
- A bare `--until` date always ended 24 hours after its midnight, so on the day
  daylight saving starts or ends the range ran an hour into the next day or
  stopped an hour short. It now ends with that calendar day.
- `--until today` stopped at today's midnight and left today out. It now runs to
  the end of today, as a date written out does.
- `report --compare` counted the records of the boundary second in both
  periods. The previous period now ends one second before the current one
  begins, and is exactly as long.
- A source root that exists but cannot be read was taken for an empty one, and
  `ingest` reported success. It is now an error naming the source; the other
  source is still ingested and its result printed, and `watch` goes on. A root
  that does not exist stays normal.
- A source root that is itself a symlink was never entered, so nothing under it
  was ingested.
- A data directory with `?` in its path put the store somewhere else. The path
  is now handed to SQLite escaped.

### Changed

- `make package` runs `govulncheck ./...` first (`make vuln`) and stops on a
  finding, so a release cannot be built past one.
- `make vuln` — and so `make package` — scans every platform in `PLATFORMS`,
  with the environment `build-all` builds each with. It scanned the host's
  build alone, so an advisory in a Linux- or Windows-only package could not
  stop a release.

## [0.9.2] - 2026-11-10

### Fixed

- **`claude-fable-5-2` was priced at $0.** Claude Fable 5.2 and Claude Mythos
  5.2 were absent from the rate table, so their turns were stored at $0 — the
  gap each new model has opened. Both are **$8 / $40** per 1M tokens, below
  5.1's $10 / $50, with cache writes at the standard multipliers ($10 / $16)
  and cache reads at the footnoted **0.025×** ($0.20/MTok) they share with
  5.1. They are the first Fable-tier models with a **fast tier, $16 / $80**.
  Run `claude-usage-lens reprice` once after upgrading to recompute the rows
  already stored at $0.

### Changed

- Every other row was re-checked against the pricing page and is unchanged
  (`models` footer: 2026-11-10).

## [0.9.1] - 2026-11-04

### Changed

- **The config file is read by nlink-jp/toml** (v0.1.1) instead of the
  third-party `BurntSushi/toml`, so the tool carries no TOML code from
  outside the organization. The file reads as before: unknown keys are still
  refused, each named in the error.

## [0.9.0] - 2026-10-14

### Added

- **`claude-haiku-5-5` is priced, including its long-context tier.** Claude
  Haiku 5.5 (released 2026-10-07) was absent from the rate table, so its turns
  would have been stored at $0 — the gap each new model has opened. It is the
  first model priced by prompt length: **$0.10 / $0.50** per 1M tokens for a
  prompt of up to 100,000 tokens and **$0.50 / $2.50** for one over it, with
  the standard cache multipliers on top of either pair ($0.125 / $0.20 / $0.01
  and $0.625 / $1 / $0.05). The prompt counts uncached input, cache reads and
  cache writes, and each request is priced on its own, so the tier is chosen
  per record and output follows it. No fast tier. No Haiku 5.5 turn had been
  recorded on the author's machine yet.
- **Long-context tiers in config.** `[pricing.models."<id>"]` accepts
  `long_context_threshold`, `long_input_per_mtok` and `long_output_per_mtok`,
  inheriting field by field like every other rate. A threshold with no long
  price is ignored rather than billing long prompts at $0.
- **`models` shows a `LONG-CONTEXT` column** (`>100k $0.50/$2.50`, or `—` for
  flat pricing). `models --json` gains `LongContextThreshold`,
  `LongInputPerMTok` and `LongOutputPerMTok`.

### Fixed

- **`claude-sonnet-5-5` cache reads are priced at 0.05× ($0.10 / MTok).** The
  pricing page listed Sonnet 5.5's cache read at the standard 0.1× ($0.20) when
  v0.8.1 was checked on 2026-09-29; it now lists $0.10 in the table and names
  Sonnet 5.5 beside Opus 5.5 in the 0.05× footnote. v0.8.1 therefore
  overstated Sonnet 5.5 cache reads by 2× — on the author's store, $2.38 of
  $11.65 across 178 records. Run `reprice` once to correct stored history.
  No other price changed; the table is re-verified against the pricing page
  (`models` footer: 2026-10-14).

## [0.8.1] - 2026-09-29

### Fixed

- **`claude-sonnet-5-5` is priced.** Claude Sonnet 5.5 was released after v0.8.0
  and was absent from the rate table, so its turns would have been stored at $0
  — the gap Opus 5 (v0.5.0), Fable 5.1 (v0.7.0) and Opus 5.5 (v0.8.0) each
  opened. Added at **$2 / $10** per 1M tokens with the **standard 0.1× cache
  read**. Its cache-read price ($0.20 / MTok) equals Opus 5.5's, but on a $2 base
  that is the ordinary 0.1×, not Opus 5.5's footnoted 0.05×. It has no fast tier.
  No other price changed; the table is re-verified against the pricing page
  (`models` footer: 2026-09-29). No Sonnet 5.5 turn had been recorded on the
  author's machine yet, so no `reprice` was needed there; if `report --summary`
  shows `claude-sonnet-5-5` among the unpriced models, run `reprice` once.
- **The Linux archives no longer carry macOS file metadata.** macOS `tar` wrote
  each bundled file's extended attributes (`com.apple.provenance`, and a Dropbox
  attribute where the tree is synced) into the `.tar.gz` twice: as AppleDouble
  `._` members, which GNU tar extracts as stray `._<name>` files beside the real
  ones, and as `LIBARCHIVE.xattr.*` / `SCHILY.xattr.*` pax headers, which it
  reports as unknown keywords. `make package` now archives with
  `COPYFILE_DISABLE=1 tar --no-xattrs`; each setting stops one of the two.
  Archives already published still carry them; the files themselves are
  unaffected.

### Internal

- `make verify-release` also judges each Linux archive: no AppleDouble or other
  macOS metadata members — listed with `--options 'tar:!mac-ext'`, because a
  plain macOS listing folds `._` members away — no extended attributes as pax
  headers, and exactly the canonical binary, `README.md` and `LICENSE`, compared
  in the C locale.
- The Linux-archive check in `make verify-release` reads each archive's pax
  headers with Python's `tarfile` instead of grepping the decompressed stream,
  which also matched file text that names the keywords (a bundled CHANGELOG,
  for one).

## [0.8.0] - 2026-09-23

### Fixed

- **`claude-opus-5-5` was priced at $0.** Claude Opus 5.5 was released after
  v0.7.0 and was absent from the rate table, so every turn on it was stored as
  free — the same gap as Opus 5 (v0.5.0) and Fable 5.1 (v0.7.0). Added at
  **$4 / $20** per 1M tokens with **cache reads at 0.05×** ($0.20 / MTok, the
  pricing page's second footnoted exception to 0.1×) and a **$8 / $40 fast
  tier**. None of the three terms matches Opus 5, so its entry could not be
  copied. Run `reprice` once after upgrading to fix rows already stored.
- **Fast-mode prices are per model.** The fast tier was a single $10/$50
  constant; Opus 5.5's $8/$40 made it per model. Opus 5 / Opus 4.8 are unchanged.

### Added

- **Retired models** still listed on the pricing page — Claude Opus 4.1 and
  Opus 4 ($15 / $75), Sonnet 4 ($3 / $15) and Haiku 3.5 ($0.80 / $4) — so older
  transcripts that mention them are not stored at $0.

### Changed

- The built-in table was re-verified against the pricing page on 2026-09-23
  (`models` prints the date). All other prices are unchanged.

- **`make verify-release` now fails closed.** Its last block chained unzip, the
  packaged binary's `--version` and `spctl` with `&&` and ended the whole chain
  in `|| true`, so a zip that did not unpack or a binary that did not run exited
  0 and the upload proceeded. Each step is now judged on its own, the packaged
  binary's `--version` must contain the tag being released, and only the
  informational `spctl` line may be ignored. Matches the org template
  (CONVENTIONS.md §Code Signing → Verifying a release).

## [0.7.0] - 2026-09-02

### Fixed

- **`claude-fable-5-1` was priced at $0.** Claude Fable 5.1 became Claude
  Code's default model and was absent from the rate table, so — as with Opus 5
  in v0.5.0 — every turn on it was stored as free. Added at **$10 / $50** per
  1M tokens with **cache reads at 0.025×** ($0.25 / MTok): the pricing page
  footnotes Fable 5.1 and Mythos 5.1 as the one exception to the 0.1× cache-read
  rule, and it is the term that matters — on the author's data cache reads are
  about 69% of a Fable session's notional cost, so copying Fable 5's entry
  would have overstated Fable 5.1 by roughly 2×. `claude-mythos-5-1` is added
  on the same terms. Neither has a fast tier (Opus 5 / Opus 4.8 only).

  **After updating, run `claude-usage-lens reprice` once** — records already
  in your store keep their $0 until repriced.

- **Sonnet 5 stays at $2 / $10.** The table carried the $3 / $15 that was
  scheduled for 2026-09-01; the pricing page now states that increase will not
  occur, so the launch price is the standard price. Stored Sonnet 5 rows were
  overstated by 50% and are corrected by the same `reprice`.

### Added

- **`report --summary` reports unpriced records** — the Claude Code records
  in the period that carry tokens yet are stored at $0, with a per-model
  breakdown (`unpriced_records` / `unpriced_models` in `--json`). Derived from
  the stored rows alone, so it needs no rate table and also flags rows that are
  priced now but not yet `reprice`d. Until now the only signal was a stderr
  warning at ingest time, which the menu-bar app never showed; the app
  (claude-usage-lens-gui v0.3.0) renders this count as a badge.

### Changed

- `config.example.toml` and the READMEs no longer use Sonnet 5's introductory
  rate as the override example, since that rate is now the built-in price.

## [0.6.0] - 2026-08-08

### Added

- **Real-quota calibration** (ADR-0001, `docs/adr/0001-limit-calibration.md`).
  The actual subscription quota is server-side and appears in no local log, so
  it cannot be collected; the private OAuth endpoint Claude Code's `/usage`
  screen uses was deliberately rejected (undocumented, breaks at will). Instead:
  - **`calibrate add --utilization <pct> --resets-at <datetime>`** records the
    official percentage read off the `/usage` screen. The effective weekly cap
    is derived as `window consumption ÷ percentage` on both bases (notional
    USD and in+out tokens), at query time — `reprice` and late ingests refine
    it retroactively. `calibrate list` / `calibrate remove --id N` manage
    points. Derivation-poisoning inputs (0 %, an empty window, an observed-at
    outside the reset window) are rejected with clear errors.
  - **`limits`** reports the calibrated state of the current weekly window:
    derived caps, consumption, estimated utilization per basis, remaining
    headroom, calibration age, and any rate-limit events in the window.
    `--json` is the contract the GUI's weekly monitor consumes;
    `calibrated: false` signals "fall back to the assumed budget".
  - **`ingest` captures 429 rate-limit events** from Claude Code transcripts
    (`system/api_error` records with status 429 or a non-null `rateLimits`
    payload) into a new `limit_events` table, keyed by record uuid. The
    payload is stored verbatim — its schema has never been observed populated,
    so nothing is interpreted from it and a future schema cannot break ingest.
    Each event is ground truth for "the quota was exhausted at this instant".
- **Store schema migration**: new `limit_events` and `calibrations` tables are
  created transparently on open; an existing `usage.db` keeps its history.

### Notes

- The derived cap is **local-visible**: claude.ai web/mobile usage is not in
  the logs, but a stable usage mix is absorbed by the calibration itself.
  Re-calibrate occasionally, and after plan/promotion changes.
- Weekly window only in v1; the 5-hour window resets too fast for manual
  calibration to be meaningful. Limit events are captured from the `code`
  source only (Cowork ingestion deliberately reads just `audit.jsonl`).

## [0.5.0] - 2026-07-26

### Fixed

- **`claude-opus-5` was priced at $0.** The model was absent from the rate table,
  and an unknown model is costed as free by design (that is how `<synthetic>` is
  handled), so every Opus 5 turn silently contributed nothing to reports. Added at
  **$5 / $25** per 1M tokens (input / output), matching Opus 4.8.

- **Fast mode was billed at standard rates.** `speed: "fast"` (Claude Code's
  `/fast`, on Opus 5 and Opus 4.8) costs **$10 / $50** per 1M tokens rather than
  $5 / $25, so a fast-mode turn was under-counted 2×. The transcript records it
  as `message.usage.speed`; it is now parsed, stored, and priced, with the cache
  multipliers applying on top of the fast base price. A fast-flagged record on a
  model with no fast tier falls back to standard rates — what the API itself does
  (Opus 4.6 serves such a request at standard rates; Opus 4.7 rejects it).

  Records ingested before this release carry no stored speed and count as
  standard. That cannot be backfilled — ingest is incremental and those bytes are
  already consumed — so only newly ingested turns are speed-accurate. No fast-mode
  usage was found in the author's local logs, so the practical impact is zero.

### Added

- **`reprice`** — recomputes the cost of stored **Claude Code** records from the
  token counts already in the store, so a rate-table change applies to history
  instead of only to records ingested afterwards. Ingest is incremental (consumed
  bytes are never re-read, upsert is DO NOTHING), so before this the only remedy
  was deleting `usage.db` — which throws away the accumulated history of sessions
  Claude Code has since auto-deleted. `--dry-run` previews the delta. Cowork rows
  are never repriced: their cost is Anthropic's audited `total_cost_usd`.
- **Unpriced-model warning** on `ingest` and `reprice` — lists any billable model
  missing from the rate table, with a record count, so a $0 shortfall is visible
  instead of silent. `<synthetic>` is excluded (legitimately free).
- **`config.toml` is now actually read** (`core/config`). `[sources]` and
  `[pricing.models]` had been documented in `config.example.toml`, both READMEs,
  the `models` footer and `doctor` output since the first release, but no code
  parsed the file — a user config silently did nothing. Now:
  - `[sources] code_root / cowork_root` override the OS-inferred source roots,
    as do the new `--code-root` / `--cowork-root` flags.
  - `[pricing.models."<id>"]` overrides or adds rate-table entries. Every field
    is optional and **inherits** when omitted (from the built-in entry, or from
    the standard cache multipliers for an unknown model), so overriding one price
    cannot silently zero the rest of the entry.
  - `--config PATH` selects a different file; precedence is flags > file >
    built-in defaults.
  - **Unknown keys are rejected** with an error naming them, and negative rates
    are rejected — a typo that looks like it works is the failure this file is
    supposed to prevent.
  - `doctor` reports the config path, whether it loaded, which models you
    repriced, and which source paths differ from the OS default; an invalid
    config makes it exit non-zero.
  - `models` gains a SOURCE column marking each row `built-in` or `config`,
    plus FAST-IN / FAST-OUT columns for the fast-mode tier.
- **Store schema migration.** `usage_records` gains a `speed` column, added in
  place on `Open` when absent, so an existing `usage.db` keeps its accumulated
  history instead of needing a rebuild.

## [0.4.0] - 2026-07-12

### Removed

- **darwin/amd64 (Intel) pre-built binary.** macOS releases now ship
  **arm64 only**, per the org-wide policy (darwin is Apple-Silicon only; no
  universal binaries). Intel Mac users can build from source.

### Changed

- **Linux release archives are now `.tar.gz`** (darwin/windows remain `.zip`),
  per `nlink-jp/.github` CONVENTIONS.md §Release Archive Standard.
- **`LICENSE` is now bundled** in every release archive alongside `README.md`.
- **darwin code-signature identifier** is now the canonical `claude-usage-lens`.

No change to the binary's behaviour — a packaging / build-config release.

## [0.3.1] - 2026-07-06

### Added
- `--since` / `--until` now accept an exact datetime — `2026-07-01T09:00`
  (`[:SS]` optional, interpreted in `--tz`) or an RFC3339 timestamp — in addition
  to a bare date / `Nd` / `today`. Enables filtering from a precise instant (e.g.
  a weekly-reset boundary), used by the GUI's weekly-budget monitor.

## [0.3.0] - 2026-07-05

### Changed
- **Day boundaries and `today` now use the local timezone by default** (previously
  UTC). A user in, say, JST now sees "today" reset at their local midnight instead
  of 09:00. Stored timestamps are unaffected — buckets are computed at query time —
  so no store rebuild is needed. Use `--tz utc` to restore the previous behavior.

### Added
- `report --tz local|utc|<IANA>` — choose the timezone for `today`,
  `--since`/`--until`, and the day/hour/week/month buckets (e.g. `--tz Asia/Tokyo`).

### Docs
- Note the Windows limitation of the store-permission hardening: UNIX modes
  (`0700`/`0600`) don't apply on Windows (Go's `chmod` only toggles read-only),
  where protection relies on the user-profile ACLs instead; NTFS ACLs are out of
  scope.

## [0.2.2] - 2026-07-05

Security & robustness hardening from an external code review (no Critical/High
findings; these are defense-in-depth improvements).

### Security
- Store is now owner-only: the data dir is created/tightened to `0700` (also
  shielding the WAL/SHM sidecars, including on existing installs) and the DB file
  is `0600`, instead of relying on the umask ([#1](https://github.com/nlink-jp/claude-usage-lens/issues/1)).
- The daemon-log fallback uses the per-user `os.TempDir()` instead of the
  world-writable, sticky `/tmp`, closing a symlink/pre-creation race on shared
  machines ([#2](https://github.com/nlink-jp/claude-usage-lens/issues/2)).

### Changed
- Discovery aborts with a clear error if a scan exceeds a high entry cap
  (1,000,000) — a safety net against a source root misconfigured to a filesystem
  root; never a silent truncation ([#3](https://github.com/nlink-jp/claude-usage-lens/issues/3)).

## [0.2.1] - 2026-07-05

### Added
- `report --dense` — fill gaps in a time series with zero-cost buckets so a
  daily/hourly/weekly/monthly series is contiguous (empty days show as $0),
  for a single time `--group-by`. Opt-in; default output is unchanged. Enables a
  gap-free daily chart in the GUI front-end.

## [0.2.0] - 2026-07-05

Accuracy release. Cowork cost is now taken straight from its `audit.jsonl`
(exact — including internal helper calls the transcript omits); web search is
priced; and the rate table is verified against Anthropic's live pricing (no
long-context premium). **Migration: delete `usage.db` once** so Cowork rows
re-ingest from audit.

### Fixed
- Web-search cost is now priced at $0.01/request ($10 per 1,000 searches, per
  Anthropic's pricing) instead of $0. This closes the last reconstruction gap —
  e.g. a session's haiku cost that looked ~25% high was exactly its 52 web
  searches. (Web fetch remains free.) Re-price existing rows by rebuilding the
  store (`rm usage.db`); impact on `code` is small (web search is usually absent).

### Verified
- Pricing checked against Anthropic's live pricing page (2026-07-05): **no
  long-context premium** — all current models include the 1M context window at
  standard per-token pricing, so the flat per-model table and the `[1m]`→base
  normalization are correct (confirmed empirically: `claude-opus-4-8[1m]`
  reconstructs at exactly $5/$25). Cache multipliers (5m 1.25× / 1h 2× /
  read 0.1×) and base rates all match.

### Changed
- **Cowork cost is now exact.** `ingest` sources Cowork cost straight from its
  `audit.jsonl` (Anthropic's `total_cost_usd` / `modelUsage`) instead of computing
  from the transcript, so the Cowork total matches to the cent and includes
  internal helper calls (e.g. haiku for titles) the transcript omits. Claude Code
  (`code`) remains transcript-computed (no audit log); `verify` measures that gap.
  Model variant tags like `[1m]` are normalized to the base model for grouping.
  **Migration: delete `usage.db` once** so Cowork rows re-ingest from audit
  (old transcript-based Cowork rows would otherwise double-count).

### Added
- `audit.ParseRecords` — turn an audit.jsonl into priced records (one per
  result-event × model), keyed by `uuid:model` for idempotent upsert. Tested.

## [0.1.0] - 2026-07-05

First release. A pipe-friendly CLI that parses Claude Code / Cowork local
session logs to collect token usage and compute API list-price-equivalent
(notional) cost, accumulate it in a durable SQLite store, and report it by
day / session / project / model — with near-real-time `watch`, period analysis,
and `verify` against Cowork's own audit ground truth.

### Added (Phase 2 — near-real-time)
- `watch` — poll the sources on an interval, incrementally ingest each tick, and
  print live cost deltas; graceful Ctrl-C shutdown. (Polling, not fsnotify:
  simpler and robust against deep, dynamically-created session trees; no new dep.)
- `daemon install|uninstall|status` — periodic-ingest service via macOS launchd
  (`--dry-run` previews the plist). Windows/Linux report unsupported with a
  pointer to schedule `ingest` via the native scheduler. Per-OS via build tags in
  `core/platform` (scheduler_darwin.go / scheduler_other.go).

### Added (validation — Phase 1 step 6)
- `core/audit` — parse Cowork audit.jsonl ground-truth cost (result events'
  `total_cost_usd` + per-model `modelUsage`).
- `verify` command — cross-check computed cost vs audit per session, with
  Δ/Δ%. On the author's data, aggregate agrees within ~5% (one session exact).
- `pricing.Lookup` normalizes variant tags like `[1m]` (1M-context) to the base
  alias, alongside dated-snapshot suffixes.

### Added (analysis features)
- `report` time granularity: `--group-by hour|week|month` (in addition to day).
- `report --sort key|cost|input|output|records|cache` + `--top N`.
- `report --summary` — period stats: active days, daily average, peak day, and
  a 30-day cost projection.
- `report --compare` — this period vs the preceding equal-length period (Δ, Δ%).
- `report --model` / `--project` substring filters.

### Added (Phase 1 — working pipeline)
- `pricing.Default()` — current per-model rates (2026-07-05) with cache/tier
  multipliers; `Lookup` normalizes dated snapshot IDs (e.g. `-20251001`).
- `collect.ParseFile` / `ParseFrom` — JSONL parser (CRLF-safe, tolerant,
  `<synthetic>` excluded), with incremental offset reads.
- `collect.Discover` — enumerate code/cowork transcripts (cowork audit.jsonl
  excluded to avoid double-counting).
- `store` — SQLite (modernc.org/sqlite, pure-Go) persistence: idempotent upsert
  by message_id, incremental `ingest_state`, WAL mode.
- `core/ingest` — collect → dedup → price → store orchestration (incremental).
- `aggregate.Aggregate` — group-by day/session/project/model/entrypoint.
- CLI `ingest` / `report` (`--since`/`--until`/`--group-by`/`--source`/
  `--entrypoint`/`--breakdown`/`--json`) / `sessions` / `models` — implemented.
- Verified end-to-end against real transcripts (156 files → 3808 records).

### Added (Phase 2 of the RFP process — scaffold)
- Project scaffold: Go module, Makefile
  (`build` / `build-all` / `test` / `vet` / `clean`), MIT license, docs.
- `core/model` — OS-neutral types (`Usage`, `UsageRecord`, `Cost`, `PricedRecord`,
  `Source`, `Entrypoint`).
- `core/pricing` — per-model rate table with cache/tier multipliers (default table
  intentionally empty pending real prices).
- `core/cost` — pure cost engine (`Compute`, `ComputeRecord`) **with tests**;
  handles cache 1h/5m, service tier, web tools; `<synthetic>` is free.
- `core/collect` — `Dedup` (by `message.id`) **with tests**; `ParseFile` /
  `Discover` stubbed for Phase 1.
- `core/aggregate`, `core/store` — interfaces and stubs (SQLite via
  modernc.org/sqlite, pure-Go) for Phase 1.
- `core/platform` — build-tagged OS path resolution (darwin/windows/linux)
  **with tests**; `SourceRoots` / `ConfigDir` / `DataDir`.
- CLI dispatch (stdlib `flag`) with `ingest` / `report` / `sessions` / `models` /
  `watch` wired as stubs, and `doctor` fully implemented (diagnoses resolved paths).

### Notes
- Costs are an API list-price **equivalent** (notional), not an actual bill.
- Windows / Linux support is **experimental** — source paths are inferred and
  unverified on real hardware.

[Unreleased]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.10.1...HEAD
[0.10.1]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.10.0...v0.10.1
[0.10.0]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.9.2...v0.10.0
[0.9.2]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.9.1...v0.9.2
[0.9.1]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.9.0...v0.9.1
[0.9.0]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.8.1...v0.9.0
[0.8.1]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.8.0...v0.8.1
[0.8.0]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.3.1...v0.4.0
[0.3.1]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.3.0...v0.3.1
[0.3.0]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.2.2...v0.3.0
[0.2.2]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.2.1...v0.2.2
[0.2.1]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/nlink-jp/claude-usage-lens/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/nlink-jp/claude-usage-lens/releases/tag/v0.1.0
