# claude-usage-lens MCP — manual

This server reports the token usage and cost of **Claude Code** and **Cowork**
on this machine. It reads a local store that another program fills, and nothing
else: it never opens a transcript, writes a file or uses the network.

This page is the manual. The token usage is `get_summary` and `get_report`.

| Question | Tool |
|---|---|
| How much did I use today, this week, since a date? | `get_summary` |
| Is that more than before? | `get_summary` with `compare_previous` |
| Which project, model, session or day took it? | `get_report` |
| How much of the weekly quota is left? | `get_limits` |

## Costs are not a bill

Every cost is what the same tokens would cost at the **API list price**
(`cost_basis: "list_price_equivalent"`). A Max or Pro subscription is not billed
per token. Say so when you report an amount.

`unpriced_records` in a summary counts records stored at $0 because their model
had no price yet; `unpriced_models` names the models. The cost is then too low.

## Is the data fresh?

Answers carry `data`:

- `last_ingest_at` — the last ingest the store shows, or `null`. One that was cut
  short, or left out or could not read one of the places it reads, does not count.
- `newest_record_at` — the newest usage record, or `null`.
- `note` — there only when recent usage **may** be missing: the last ingest is
  over 30 minutes old or unknown, or it skipped files. Pass it on to the user.

This server cannot ingest. The user starts claude-usage-lens-gui, runs
`claude-usage-lens ingest` once, or installs `claude-usage-lens daemon`.

## Tools

Unknown arguments and values outside a listed set are refused, not ignored.
An empty string counts as an argument left out.
Times are RFC 3339 with an offset.

### `get_usage`

This manual. No arguments. It needs no store.

### `get_summary`

Totals of one period. Arguments, all optional:

- `since` — `today` (default), `Nd` (N days back from now), `YYYY-MM-DD`,
  `YYYY-MM-DDTHH:MM`, RFC 3339, or `all` for everything stored.
- `until` — the same forms except `all`; included. A bare date runs to the end
  of that day. Default: now.
- `tz` — `local` (default), `utc` or an IANA name. It decides where days begin.
- `source` — `all` (default), `code` (Claude Code) or `cowork`.
- `entrypoint` — exact match, such as `cli` or `claude-desktop`.
- `model`, `project` — kept when the model id or the project path contains it.
- `compare_previous` — also total the equally long period right before. Not with
  `since: "all"`.

Answer: the period (`since` is `null` for `all`, `until`, `tz`), `first_day`,
`last_day`, `active_days`, `records`, `input_tokens`, `output_tokens`,
`cache_tokens` (read and written), `total_usd`, `daily_avg_usd` (per active
day), `peak_day`, `peak_usd`, `projection_30d_usd` (the daily average × 30),
`unpriced_records`, `unpriced_models`, and `previous` when asked for.

### `get_report`

Rows of a breakdown. The arguments of `get_summary` except `compare_previous`,
with `since` defaulting to `7d`, and:

- `group_by` — one or more of `hour`, `day`, `week`, `month`, `session`,
  `project`, `model`, `entrypoint`, each once. Default `["day"]`.
- `sort` — `key` (ascending), or `cost`, `input`, `output`, `records`, `cache`
  (largest first). Default: `key` when the first `group_by` is a time, else
  `cost`.
- `limit` — rows per page, 1 to 200, default 50. `offset` — default 0.

Answer: `rows`, each with `keys` (the value of every dimension, e.g.
`{"day": "2026-12-17", "model": "claude-opus-5-5"}`), `records`, the token
counts and `cost_usd`; `total_rows`; `totals` over **all** rows, not the page;
`next_offset` when more rows follow. A bucket without usage has no row.

**Next page.** Pass the `since`, `until` and `tz` of the first answer, the same
filters, `group_by` and `sort`, and `next_offset` as `offset`. (`since: "all"`
answers `null`: pass `all` again.) Compare `rows_id`: while it is the same, the
pages come from the same list. If it changed, usage was ingested in between and
a row may be missing or repeated — start over from the first page.

To find what cost most, sort by `cost` and read the first page.

### `get_limits`

An **estimate** of the weekly quota. No arguments. The official remaining quota
cannot be read by a program: this projects from a percentage the user copied
from the `/usage` screen of Claude Code.

- `calibrated: false` — no usable reading. `how_to_calibrate` says what the user
  does. This is a normal answer, not an error.
- `status.calibration.age_days` — the age of the reading. The estimate drifts as
  the mix of models and the plan change; over a week old, suggest a new reading.
- `status.caps`, `consumed`, `remaining` — on two bases, cost and input+output
  tokens. `utilization_cost_pct` and `utilization_tokens_pct` can differ.
- `status.window_end` — the next reset.
- `limit_events` — how often the limit was hit in this window, the newest 10.

Use on claude.ai or on another machine is not in the local records; the
calibration absorbs it only while its share stays about the same.

## Errors

A failed call answers `{"code", "message", "details"}`.

| `code` | When | What to do |
|---|---|---|
| `invalid_arguments` | An unknown argument, a wrong type, a value outside its set, a `since` in the future, or an `until` before `since`. `details.argument` names it. | Fix it and call again. |
| `no_data` | There is no store on this machine yet. | Ask the user to start claude-usage-lens-gui or run `claude-usage-lens ingest`. |
| `store_outdated` | An older version wrote the store. | Ask the user to run `claude-usage-lens ingest` once. |
| `store_unreadable` | The store cannot be opened or read, or kept changing while it was read. | Call again. If it stays, check the file's permissions and the sandbox this server runs in. |
| `response_too_large` | The answer is over 256 KiB. | Pass a smaller `limit`, or narrow the period. |
| `internal_error` | A defect. | Report it with the message. |
