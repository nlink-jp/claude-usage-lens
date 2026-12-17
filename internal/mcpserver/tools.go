package mcpserver

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nlink-jp/mcptool"

	"github.com/nlink-jp/claude-usage-lens/core/aggregate"
	"github.com/nlink-jp/claude-usage-lens/core/limits"
	"github.com/nlink-jp/claude-usage-lens/core/model"
	"github.com/nlink-jp/claude-usage-lens/core/query"
	"github.com/nlink-jp/claude-usage-lens/core/store"
)

// usageMarkdown is the manual get_usage returns. usage_test.go holds it to the
// tools, the argument names and the error codes.
//
//go:embed usage.md
var usageMarkdown string

// instructions is what a client reads when it opens the server.
const instructions = "claude-usage-lens reports the token usage and cost of Claude Code and Cowork on this machine, from a local store another program fills. " +
	"get_summary totals a period, get_report breaks it down by day, project, model or session, and get_limits estimates the weekly quota from the user's last calibration. " +
	"Costs are API list-price equivalents, not a bill. Read data.note when it is there: recent usage may be missing. " +
	"get_usage returns the manual, not the usage."

const (
	defaultLimit = 50
	maxLimit     = 200
	maxEvents    = 10
)

var (
	sources    = []string{"all", "code", "cowork"}
	dimensions = []string{"hour", "day", "week", "month", "session", "project", "model", "entrypoint"}
	sorts      = []string{"key", "cost", "input", "output", "records", "cache"}
)

// readOnly marks a tool that changes nothing and reaches nothing outside this
// machine.
var readOnly = json.RawMessage(`{"readOnlyHint":true,"openWorldHint":false}`)

type props map[string]any

// tool builds a definition. The schema is closed here, once for every tool.
func tool(name, description string, p props) mcptool.Tool {
	schema, err := json.Marshal(map[string]any{"type": "object", "properties": p, "additionalProperties": false})
	if err != nil {
		panic(err) // literals only
	}
	return mcptool.Tool{Name: name, Description: description, InputSchema: schema, Annotations: readOnly}
}

func str(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func oneOf(values []string, def, description string) map[string]any {
	m := map[string]any{"type": "string", "enum": values, "description": description}
	if def != "" {
		m["default"] = def
	}
	return m
}

// with adds q to a copy of p.
func (p props) with(q props) props {
	out := props{}
	for _, m := range []props{p, q} {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// --- get_usage ---

func (s *service) addUsage(ms *mcptool.Server) error {
	return mcptool.AddNoArgs(ms, tool("get_usage",
		"Return this server's manual (markdown) — not the token usage, which is get_summary. "+
			"The manual covers every argument and answer, how to page, how to judge how fresh the data is, and the error table.",
		props{}),
		func(context.Context) (any, error) { return mcptool.Text(usageMarkdown), nil })
}

// --- the range and filters get_summary and get_report share ---

type selection struct {
	Since      string `json:"since"`
	Until      string `json:"until"`
	TZ         string `json:"tz"`
	Source     string `json:"source"`
	Entrypoint string `json:"entrypoint"`
	Model      string `json:"model"`
	Project    string `json:"project"`
}

func selectionProps(sinceDefault string) props {
	since := str("Start of the period: today, Nd (N days back from now, e.g. 7d), YYYY-MM-DD, YYYY-MM-DDTHH:MM, RFC 3339, or all for everything stored. Default " + sinceDefault + ".")
	since["default"] = sinceDefault
	return props{
		"since":      since,
		"until":      str("End of the period, included, in the same forms except all. A bare date runs to the end of that day. Default: now."),
		"tz":         str("Timezone of the dates and of the hour, day, week and month buckets: local (default), utc, or an IANA name such as Asia/Tokyo."),
		"source":     oneOf(sources, "all", "code is Claude Code, cowork is Cowork."),
		"entrypoint": str("Keep only this entrypoint, matched exactly, e.g. cli, claude-desktop, sdk-py, local-agent."),
		"model":      str("Keep only models whose id contains this, e.g. opus."),
		"project":    str("Keep only projects whose path contains this."),
	}
}

// period is a selection read against the clock: both ends are known, so an
// answer can name them and a next page can ask for the same ones.
type period struct {
	rng    query.Range // Since 0 = everything
	filter query.Filter
	loc    *time.Location
	now    time.Time
}

func (s *service) period(a selection, sinceDefault string) (period, error) {
	p := period{now: s.now()}
	var err error
	if p.loc, err = query.ParseTZ(a.TZ); err != nil {
		return p, invalid("tz", "%v", err)
	}
	src := a.Source
	if src != "" && !slices.Contains(sources, src) {
		return p, invalid("source", "source is %q; it must be one of %s", src, strings.Join(sources, ", "))
	}
	if p.filter.Source, err = query.ParseSource(src); err != nil {
		return p, invalid("source", "%v", err)
	}
	p.filter.Entrypoint, p.filter.Model, p.filter.Project = a.Entrypoint, a.Model, a.Project

	since := strings.TrimSpace(a.Since)
	if since == "" {
		since = sinceDefault
	}
	if since != "all" {
		if p.rng.Since, err = query.ParseInstant(since, p.loc, p.now); err != nil {
			return p, invalid("since", "%v", err)
		}
		if p.rng.Since > p.now.Unix() {
			return p, invalid("since", "since %q is in the future", since)
		}
		p.rng.Since = max(p.rng.Since, 0) // before 1970 is before every record
	}
	if p.rng.Until, err = query.ParseEnd(a.Until, p.loc, p.now); err != nil {
		return p, invalid("until", "%v", err)
	}
	if strings.TrimSpace(a.Until) == "" {
		p.rng.Until = p.now.Unix()
	}
	if p.rng.Until < max(p.rng.Since, 1) {
		return p, invalid("until", "until %q is before since %q", a.Until, since)
	}
	return p, nil
}

// span is the period as an answer names it. since is null for everything.
type span struct {
	Since *string `json:"since"`
	Until *string `json:"until"`
	TZ    string  `json:"tz"`
}

func (p period) span(r query.Range) span {
	out := span{TZ: p.loc.String(), Until: stamp(time.Unix(r.Until, 0), p.loc)}
	if r.Since > 0 {
		out.Since = stamp(time.Unix(r.Since, 0), p.loc)
	}
	return out
}

// --- get_summary ---

type summaryArgs struct {
	selection
	ComparePrevious bool `json:"compare_previous"`
}

type summaryAnswer struct {
	span
	aggregate.Summary
	Previous  *previous `json:"previous,omitempty"`
	CostBasis string    `json:"cost_basis"`
	Data      data      `json:"data"`
}

// previous is the equally long period before the one asked for.
type previous struct {
	Since *string `json:"since"`
	Until *string `json:"until"`
	query.Totals
}

func (s *service) addSummary(ms *mcptool.Server) error {
	return mcptool.Add(ms, tool("get_summary",
		"Total token usage and cost of Claude Code and Cowork on this machine over a period (default: today): records, input, output and cache tokens, cost, daily average, peak day, 30-day projection, and records no price was known for. "+
			"The cost is an API list-price equivalent, not a bill. compare_previous adds the equally long period before it.",
		selectionProps("today").with(props{
			"compare_previous": map[string]any{"type": "boolean", "default": false, "description": "Also total the equally long period right before this one. Not with since: all."},
		})), s.summary)
}

func (s *service) summary(ctx context.Context, a summaryArgs) (any, error) {
	p, err := s.period(a.selection, "today")
	if err != nil {
		return nil, err
	}
	if a.ComparePrevious && p.rng.Since == 0 {
		return nil, invalid("compare_previous", "compare_previous needs a period with a start; since is all")
	}
	var cur, prev []model.PricedRecord
	before := p.rng.Previous(p.now)
	d, err := s.view(ctx, p.now, p.loc, func(r store.Reader) (err error) {
		if cur, err = query.Load(r, p.rng, p.filter); err != nil || !a.ComparePrevious {
			return err
		}
		prev, err = query.Load(r, before, p.filter)
		return err
	})
	if err != nil {
		return nil, err
	}
	sum := aggregate.Summarize(cur, p.loc)
	for _, v := range []*float64{&sum.TotalUSD, &sum.DailyAvgUSD, &sum.PeakUSD, &sum.Projection30USD} {
		*v = usd(*v)
	}
	out := summaryAnswer{span: p.span(p.rng), Summary: sum, CostBasis: costBasis, Data: d}
	if a.ComparePrevious {
		t, sp := query.Sum(prev), p.span(before)
		t.CostUSD = usd(t.CostUSD)
		out.Previous = &previous{Since: sp.Since, Until: sp.Until, Totals: t}
	}
	return answer(out, "Narrow the period or add a filter.")
}

// --- get_report ---

type reportArgs struct {
	selection
	GroupBy []string `json:"group_by"`
	Sort    string   `json:"sort"`
	Limit   *int     `json:"limit"`
	Offset  int      `json:"offset"`
}

// amounts is what a row and the totals count.
type amounts struct {
	Records          int     `json:"records"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	CacheTokens      int64   `json:"cache_tokens"`
	CostUSD          float64 `json:"cost_usd"`
}

type reportRow struct {
	Keys map[string]string `json:"keys"`
	amounts
}

type reportAnswer struct {
	span
	GroupBy    []string    `json:"group_by"`
	Sort       string      `json:"sort"`
	Rows       []reportRow `json:"rows"`
	TotalRows  int         `json:"total_rows"`
	Offset     int         `json:"offset"`
	NextOffset *int        `json:"next_offset,omitempty"`
	RowsID     string      `json:"rows_id"`
	Totals     amounts     `json:"totals"`
	CostBasis  string      `json:"cost_basis"`
	Data       data        `json:"data"`
}

func (s *service) addReport(ms *mcptool.Server) error {
	return mcptool.Add(ms, tool("get_report",
		"Break the token usage and cost of Claude Code and Cowork down by time, project, model, session or entrypoint over a period (default: the last 7 days, by day). "+
			"Rows come a page at a time, with totals over all of them. For the next page pass back the since, until and tz of the first answer with next_offset, and compare rows_id. "+
			"The cost is an API list-price equivalent, not a bill.",
		selectionProps("7d").with(props{
			"group_by": map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": dimensions}, "minItems": 1, "uniqueItems": true, "default": []string{"day"},
				"description": "What a row stands for: one or more dimensions, each once. A row carries the value of each in keys."},
			"sort":   oneOf(sorts, "", "key is ascending; the rest put the largest first. Default: key when the first group_by is a time, cost otherwise."),
			"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": maxLimit, "default": defaultLimit, "description": "Rows per page."},
			"offset": map[string]any{"type": "integer", "minimum": 0, "default": 0, "description": "Index of the first row to return; pass next_offset to go on."},
		})), s.report)
}

func (s *service) report(ctx context.Context, a reportArgs) (any, error) {
	p, err := s.period(a.selection, "7d")
	if err != nil {
		return nil, err
	}
	dims, names, err := groupBy(a.GroupBy)
	if err != nil {
		return nil, err
	}
	by := a.Sort
	if by == "" {
		by = "cost"
		if aggregate.IsTimeDimension(dims[0]) {
			by = "key"
		}
	}
	if !slices.Contains(sorts, by) {
		return nil, invalid("sort", "sort is %q; it must be one of %s", by, strings.Join(sorts, ", "))
	}
	limit := defaultLimit
	if a.Limit != nil {
		limit = *a.Limit
	}
	if limit < 1 || limit > maxLimit {
		return nil, invalid("limit", "limit is %d; it must be 1 to %d", limit, maxLimit)
	}
	if a.Offset < 0 {
		return nil, invalid("offset", "offset is %d; it must be 0 or more", a.Offset)
	}

	var recs []model.PricedRecord
	d, err := s.view(ctx, p.now, p.loc, func(r store.Reader) (err error) {
		recs, err = query.Load(r, p.rng, p.filter)
		return err
	})
	if err != nil {
		return nil, err
	}
	groups := aggregate.GroupBy(recs, dims, p.loc)
	if err := aggregate.SortGroups(groups, by); err != nil {
		return nil, err
	}
	rows := make([]reportRow, len(groups))
	var totals amounts
	for i, g := range groups {
		rows[i] = reportRow{Keys: make(map[string]string, len(names)), amounts: amountsOf(g.Row)}
		for j, n := range names {
			rows[i].Keys[n] = g.Values[j]
		}
		totals.add(g.Row)
	}
	totals.CostUSD = usd(totals.CostUSD)
	id, err := rowsID(rows)
	if err != nil {
		return nil, err
	}
	out := reportAnswer{
		span: p.span(p.rng), GroupBy: names, Sort: by, Rows: []reportRow{},
		TotalRows: len(rows), Offset: a.Offset, RowsID: id, Totals: totals, CostBasis: costBasis, Data: d,
	}
	if a.Offset < len(rows) {
		end := min(a.Offset+limit, len(rows))
		out.Rows = rows[a.Offset:end]
		if end < len(rows) {
			out.NextOffset = &end
		}
	}
	return answer(out, "Pass a smaller limit, or narrow the period.")
}

// groupBy reads the dimensions, each at most once; none asked for means day.
func groupBy(asked []string) ([]aggregate.Dimension, []string, error) {
	if asked == nil {
		asked = []string{"day"}
	}
	if len(asked) == 0 {
		return nil, nil, invalid("group_by", "group_by is empty; name at least one of %s", strings.Join(dimensions, ", "))
	}
	dims := make([]aggregate.Dimension, 0, len(asked))
	for i, n := range asked {
		if !slices.Contains(dimensions, n) {
			return nil, nil, invalid("group_by", "group_by holds %q; it must be one of %s", n, strings.Join(dimensions, ", "))
		}
		if slices.Contains(asked[:i], n) {
			return nil, nil, invalid("group_by", "group_by holds %q twice", n)
		}
		dims = append(dims, aggregate.Dimension(n))
	}
	return dims, asked, nil
}

func amountsOf(r aggregate.Row) amounts {
	return amounts{Records: r.Records, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens,
		CacheReadTokens: r.CacheReadTokens, CacheWriteTokens: r.CacheWriteTokens, CacheTokens: r.CacheTokens, CostUSD: usd(r.CostUSD)}
}

func (a *amounts) add(r aggregate.Row) {
	a.Records += r.Records
	a.InputTokens += r.InputTokens
	a.OutputTokens += r.OutputTokens
	a.CacheReadTokens += r.CacheReadTokens
	a.CacheWriteTokens += r.CacheWriteTokens
	a.CacheTokens += r.CacheTokens
	a.CostUSD += r.CostUSD
}

// rowsID names the ordered rows a page was cut from. Two pages with the same
// one come from the same list; a different one means a row may be missing or
// repeated between them.
func rowsID(rows []reportRow) (string, error) {
	h := sha256.New()
	if err := json.NewEncoder(h).Encode(rows); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)[:8]), nil
}

// --- get_limits ---

type limitsAnswer struct {
	Calibrated bool           `json:"calibrated"`
	Reason     string         `json:"reason,omitempty"`
	HowTo      string         `json:"how_to_calibrate,omitempty"`
	Status     *limits.Status `json:"status,omitempty"`
	Events     *limitEvents   `json:"limit_events,omitempty"`
	CostBasis  string         `json:"cost_basis"`
	Data       data           `json:"data"`
}

// limitEvents is the times the limit was hit in the current window: how often,
// and the newest few.
type limitEvents struct {
	InWindow int          `json:"in_window"`
	Newest   []limitEvent `json:"newest"`
}

type limitEvent struct {
	Timestamp *string `json:"timestamp"`
	Source    string  `json:"source"`
	SessionID string  `json:"session_id"`
	Status    int     `json:"status"`
	Message   string  `json:"message,omitempty"`
}

const howToCalibrate = "The user opens /usage in Claude Code, reads the weekly percentage and the next reset, and runs: " +
	"claude-usage-lens calibrate add --utilization <percent> --resets-at <YYYY-MM-DDTHH:MM>"

func (s *service) addLimits(ms *mcptool.Server) error {
	return mcptool.AddNoArgs(ms, tool("get_limits",
		"Estimate where the weekly Claude quota stands: cap, consumed, remaining, next reset, and how often the limit was hit this week. "+
			"This is NOT the official remaining quota, which no program can read. It is projected from a percentage the user once copied from the /usage screen, so check status.calibration.age_days: the older it is, the less it holds. "+
			"Without a calibration it answers calibrated: false and how to make one.",
		props{}), s.limits)
}

func (s *service) limits(ctx context.Context) (any, error) {
	now := s.now()
	var l query.Limits
	d, err := s.view(ctx, now, time.Local, func(r store.Reader) (err error) {
		l, err = query.WeeklyLimits(r, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := limitsAnswer{Calibrated: l.Calibrated, Reason: l.Reason, CostBasis: costBasis, Data: d}
	if !l.Calibrated {
		out.HowTo = howToCalibrate
		return answer(out, "")
	}
	st := *l.Status
	for _, v := range []*float64{&st.Caps.CostUSD, &st.Consumed.CostUSD, &st.Remaining.CostUSD} {
		*v = usd(*v)
	}
	for _, t := range []*time.Time{&st.WindowStart, &st.WindowEnd, &st.Calibration.ObservedAt, &st.Calibration.ResetsAt} {
		*t = t.In(time.Local)
	}
	out.Status = &st
	out.Events = &limitEvents{InWindow: len(l.Events), Newest: []limitEvent{}}
	for i := len(l.Events) - 1; i >= 0 && len(out.Events.Newest) < maxEvents; i-- {
		e := l.Events[i]
		out.Events.Newest = append(out.Events.Newest, limitEvent{
			Timestamp: stamp(e.Timestamp, time.Local), Source: e.Source, SessionID: e.SessionID, Status: e.Status, Message: e.Message})
	}
	return answer(out, "")
}
