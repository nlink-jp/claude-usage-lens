# claude-usage-lens

Collect token usage and cost from **Claude Code** and **Claude Cowork** local
session logs — no Console or billing API required. Parses the local JSONL
transcripts, computes an API **list-price-equivalent** cost, accumulates it in a
durable store, and reports it by day / session / project / model.

> **Status: Phase 2.** All CLI commands work end-to-end — `ingest`, `reprice`,
> `report` (period analysis), `sessions`, `models`, `verify`, `doctor`, `watch`
> (near-real-time), and `daemon` (macOS launchd). Phase 3 is a Wails GUI over the
> same core. See [docs/en/claude-usage-lens-rfp.md](docs/en/claude-usage-lens-rfp.md).

> **Costs are notional.** The figures are the API **list-price equivalent**, not
> an actual bill. Subscription (Max/Pro) usage is not billed per token.
>
> **Two cost sources by origin:** `cowork` cost is taken straight from Cowork's
> own `audit.jsonl` (Anthropic's `total_cost_usd`) — **exact**, including internal
> helper calls. `code` (Claude Code) has no audit log, so its cost is computed
> from the transcript — a close estimate (~5%) that omits internal helper calls
> (e.g. haiku for titles) and can over-count replayed turns. The pricing itself is
> exact; `verify` quantifies the transcript-vs-audit gap.

## Why

Claude Code / Cowork leave local JSONL logs that embed per-model, per-token-type
usage (`message.usage`). This tool turns that into a usage/cost view you can
watch in near-real-time, and — because source sessions are auto-deleted — keeps a
durable copy so history is never lost.

## Install / build

```sh
make build      # → dist/claude-usage-lens   (never `go build` directly)
make test       # go test ./...
make build-all  # cross-compile release platforms (darwin arm64 only; CGO-free, pure-Go SQLite)
```

Requires Go 1.26+. No CGO, no external services.

## Commands

```
claude-usage-lens ingest     Incrementally load new/changed sessions into the store
claude-usage-lens reprice    Recompute stored Claude Code costs after a pricing change
claude-usage-lens report     Aggregate stored usage by day / session / project / model
claude-usage-lens sessions   List sessions with tokens and cost
claude-usage-lens calibrate  Record an official /usage reading to derive the real effective cap
claude-usage-lens limits     Show calibrated weekly-quota state (caps, consumption, remaining)
claude-usage-lens models     Show the pricing table and flag drift
claude-usage-lens verify     Cross-check computed cost against Cowork audit.jsonl (ground truth)
claude-usage-lens doctor     Diagnose resolved source/store/config paths
claude-usage-lens watch      Poll and ingest continuously, printing live cost deltas
claude-usage-lens daemon     Install/uninstall/status a periodic-ingest service (macOS launchd)
claude-usage-lens mcp        Serve the stored usage to an agent (read-only MCP server, stdio)
claude-usage-lens version    Print the version
```

### Near-real-time

`watch` polls the sources on an interval, runs an incremental ingest each tick
(only changed bytes are re-read), and prints a line whenever new usage lands:

```sh
claude-usage-lens watch --interval 5s
# [16:55:35] +1 rec (Δ$0.38)   now: 4652 rec / $1557.44
```

To keep the store fresh in the background without a running terminal, install a
periodic-ingest service (macOS launchd; Windows/Linux: schedule `ingest` with
your OS scheduler):

```sh
claude-usage-lens daemon install --interval 15m   # or --dry-run to preview the config
claude-usage-lens daemon status
claude-usage-lens daemon uninstall
```

### Real quota, without a private API (calibration)

The actual subscription quota lives server-side: no local log or file carries a
`utilization` / `resets_at` value, so the *real* remaining allowance cannot be
collected from logs (see `docs/en/adr/0001-limit-calibration.md`). What can be had
is a **calibration**: read the official weekly percentage off Claude Code's
`/usage` screen and record it —

```sh
claude-usage-lens calibrate add --utilization 45 --resets-at 2026-08-13T09:00
claude-usage-lens limits
# weekly window: 2026-08-06 09:00 → 2026-08-13 09:00 (resets in 4d 20h59m)
# calibration:   45.0% observed 2026-08-08 12:00 (0.0 days ago, manual)
# derived cap:   $132.40  /  660210 tokens (in+out)
# consumed:      $59.58 (45.0%)  /  297094 tokens (45.0%)
# remaining:     $72.82  /  363116 tokens
```

The effective cap is derived as `consumption(window start … reading) ÷ %` on
both bases (notional cost and in+out tokens), computed at query time — a later
`reprice` or newly ingested history refines it automatically. `calibrate list`
/ `calibrate remove --id N` manage the points; the newest usable one wins.

Caveats, by construction:

- The cap is **local-visible**: claude.ai web/mobile usage is not in the logs,
  but the calibration absorbs it as long as your usage mix stays roughly
  stable. Re-calibrating (a 10-second act) re-anchors everything — do it
  occasionally, and after plan or promotion changes.
- A reading of 0 %, or a window with no local consumption, cannot anchor a cap
  and is rejected.

`ingest` additionally captures **rate-limit events** (`429` API errors from the
Claude Code transcripts, with their raw `rateLimits` payload) into the store —
each is ground truth for "the quota was exhausted at this instant" and is
listed by `limits` when it falls in the current window.

### After a pricing change

Ingest is incremental — bytes already read are never revisited — so updating the
rate table (a newly released model, a revised price) affects only records
ingested *afterwards*. `reprice` recomputes every stored Claude Code record from
the token counts already in the store, so history is corrected in place without
rebuilding the database:

```sh
claude-usage-lens reprice --dry-run   # show what would change
claude-usage-lens reprice
```

Cowork records are never repriced — their cost is Anthropic's own audited
`total_cost_usd`, which this table cannot improve on.

`ingest` and `reprice` both warn when a record's model is absent from the rate
table. Those records are stored at **$0**, so the warning is your signal to add
the model to `core/pricing` and rerun `reprice`.

The same gap is visible after the fact: `report --summary` counts the records
in the period that carry tokens yet are stored at $0, by model (`unpriced_records`
/ `unpriced_models` in `--json`). A non-zero count means a model was released
after your build, or the table already knows it and `reprice` has not been run
yet. The menu-bar app shows this count as a badge.

### Fast mode

Claude Code's `/fast` toggle bills at a premium — **$10 / $50** instead of
$5 / $25 on Opus 5 and Opus 4.8, **$8 / $40** instead of $4 / $20 on Opus 5.6 and
Opus 5.5, **$16 / $80** instead of $8 / $40 on Fable 5.2 and Mythos 5.2 —
with the cache multipliers applying on top of the fast price. The transcript records it as `message.usage.speed`, and records are
priced accordingly — `models` shows the fast tier per model (`—` where the model
has none, in which case a fast-flagged record bills at the standard rate, matching
the API's own behaviour). Fast mode is no longer offered on Opus 4.8; its price
is kept for the turns already recorded.

Records ingested before this was modeled have no stored speed and count as
standard. Re-ingesting cannot recover it — those bytes are already consumed — so
only turns ingested from now on are speed-accurate.

### Long-context pricing (Claude Haiku 5.5)

The pricing page lists a single price pair per model — the same at any context
length — for every model except **Claude Haiku 5.5**, which is priced by prompt
length: **$0.10 / $0.50** for a prompt of up
to 100,000 tokens, **$0.50 / $2.50** for one over it. The prompt counts every
input token — uncached input, cache reads and cache writes — and each request
is priced on its own, so the tier is chosen per record; output tokens follow
the same tier. The cache multipliers apply on top of whichever pair applies.
`models` shows the tier in its `LONG-CONTEXT` column (`—` for flat pricing).

### Accuracy

`verify` compares our computed notional cost against Cowork's own
`audit.jsonl` `total_cost_usd` (Anthropic's pre-computed cost) per session.
On the author's data the aggregate agrees within ~5%, with individual sessions
ranging from exact to ~15% — run it on your machine to check the pricing model:

```sh
claude-usage-lens verify
```

`report` flags:
- **Period**: `--since` (`2026-07-01` | `2026-07-01T09:00` | RFC3339 | `7d` | `today`),
  `--until` (the same forms, included; a bare date or `today` runs to the end of that day)
- **Timezone**: `--tz local|utc|<IANA>` (default **local**) — the zone for
  `today`, `--since`/`--until`, and day/hour/week/month boundaries. Stored
  timestamps stay absolute; only the buckets shift. Use `--tz utc` for the old
  UTC behavior (e.g. aggregating across machines in different zones).
- **Group by**: `--group-by hour|day|week|month|session|project|model|entrypoint` (comma-separated)
- **Filter**: `--source code|cowork|all`, `--entrypoint`, `--model` (substring), `--project` (substring)
- **Sort/limit**: `--sort key|cost|input|output|records|cache`, `--top N`
- **Series**: `--dense` — fill gaps in a time series with zero-cost buckets, so a
  daily/hourly/weekly/monthly series is contiguous (single time `--group-by`)
- **Views**: `--breakdown` (cache read/write split), `--summary` (period stats), `--compare` (vs preceding period), `--json`

### Analysis examples

```sh
claude-usage-lens report --group-by month                    # monthly cost trend
claude-usage-lens report --group-by project --sort cost --top 5   # top cost drivers
claude-usage-lens report --since 7d --group-by day --dense   # contiguous daily series (empty days as $0)
claude-usage-lens report --since 7d --summary                # daily avg, peak, 30d projection
claude-usage-lens report --since 7d --compare                # this week vs last week (Δ%)
claude-usage-lens report --since 3d --model opus --group-by day
```

### MCP server

`claude-usage-lens mcp` lets an agent read the stored usage over stdio
([ADR-0002](docs/en/adr/0002-mcp-server.md)):

```bash
claude mcp add claude-usage-lens -- claude-usage-lens mcp
```

Or in a client's configuration — a desktop app may not search your shell's
`PATH`, so give the full path (`which claude-usage-lens`):

```json
{
  "mcpServers": {
    "claude-usage-lens": { "command": "/opt/homebrew/bin/claude-usage-lens", "args": ["mcp"] }
  }
}
```

| Tool | Answers |
|------|---------|
| `get_summary` | Totals of a period (default today), optionally beside the period before |
| `get_report` | A breakdown by hour / day / week / month / session / project / model / entrypoint, a page at a time |
| `get_limits` | The calibrated weekly quota — an estimate, never the official remaining quota |
| `get_usage` | The manual: every argument, paging, the error table (not the usage itself) |

- **It only reads.** It never ingests, opens a transcript, writes a file or uses
  the network, and it works in a sandbox that forbids writing. Something else
  must keep the store current: the GUI, `watch`, or `daemon`. Every answer says
  when the last ingest was, with a note once it is over 30 minutes old.
- **Where the answers go.** An answer reaches the provider of the model your
  agent runs on. Answers hold **project paths and session ids**, with token
  counts and times; `get_limits` also the text the API answered with when a
  limit was hit. Prompts and replies are not in the store, so they cannot be
  in an answer. Nothing changes unless you register the server.

### doctor

Run `doctor` first to confirm the tool sees your logs:

```
$ claude-usage-lens doctor
claude-usage-lens doctor (darwin/arm64)

sources:
  code    [ok     ] /Users/you/.claude/projects
           18 top-level entries
  cowork  [ok     ] /Users/you/Library/Application Support/Claude/local-agent-mode-sessions
           2 top-level entries
...
```

## Data sources

| Source | Location | Notes |
|--------|----------|-------|
| `code` | `~/.claude/projects/**/*.jsonl` | Claude Code (CLI + desktop app + SDK) |
| `cowork` | `…/Claude/local-agent-mode-sessions/**/outputs/*.jsonl` | Same schema as `code` |
| `cowork` audit | `…/local-agent-mode-sessions/**/audit.jsonl` | Pre-computed cost — used as a validation cross-check |

## Configuration

Everything works unconfigured — a missing config file is not an error. To
override, drop a TOML file in your OS config dir (see
[config.example.toml](config.example.toml) for the full schema):

```toml
[sources]                                   # when the inferred path is wrong
code_root = "/custom/path/.claude/projects"

[pricing.models."claude-opus-5"]            # e.g. a negotiated rate; other fields inherit
input_per_mtok  = 4.0
output_per_mtok = 20.0
```

- **Precedence**: command-line flags > config file > built-in / OS-inferred defaults.
- **Paths**: `[sources]`, or `--code-root` / `--cowork-root` per command.
- **Prices**: `[pricing.models."<id>"]`. Omitted fields **inherit** — from the
  built-in entry, or from the standard cache multipliers for a model this build
  does not know — so a two-line override is enough. For an unknown model, check
  the pricing page's cache-read footnote: Fable / Mythos 5.2 and 5.1 read at 0.025×
  and Opus / Sonnet 5.6 and 5.5 at 0.05× rather than the standard 0.1×, and a model
  priced like them needs `cache_read_multiplier` set explicitly. A model priced
  by prompt length takes `long_context_threshold` plus `long_input_per_mtok` /
  `long_output_per_mtok`. Run `reprice` afterwards to apply the change to
  already-stored records.
- **`--config PATH`** points at a different file.
- **Unknown keys are an error**, not silently ignored: a typo'd setting that
  looks like it works is worse than a loud failure.

`doctor` reports the config path, whether it loaded, which prices you overrode,
and which source paths differ from the OS defaults.

## Cross-platform

macOS is first-class. **Windows / Linux are experimental** — their profile paths
are inferred and unverified on real hardware. Path separators are handled via
`path/filepath`; per-OS roots live behind build tags in `core/platform`. If a path
is wrong, fix it via `[sources]` / `--code-root` / `--cowork-root` and confirm with `doctor`. WSL
users should use the Linux build.

**Store permissions on Windows:** the store is restricted to the owner (dir `0700`,
DB `0600`) on macOS/Linux. On Windows those UNIX modes don't apply — Go's `chmod`
only toggles the read-only bit — so the DB isn't owner-restricted at the file
level. In practice it lives under your user profile (`%LocalAppData%`), which is
already ACL-protected from other standard users; applying NTFS ACLs directly is
out of scope.

## License

MIT — see [LICENSE](LICENSE).
