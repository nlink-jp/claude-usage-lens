package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nlink-jp/mcp/client"
	"github.com/nlink-jp/mcptool"
	"github.com/nlink-jp/mcptool/tooltest"

	"github.com/nlink-jp/claude-usage-lens/core/aggregate"
	"github.com/nlink-jp/claude-usage-lens/core/limits"
	"github.com/nlink-jp/claude-usage-lens/core/model"
	"github.com/nlink-jp/claude-usage-lens/core/query"
	"github.com/nlink-jp/claude-usage-lens/core/store"
)

// fixture is a store and a server reading it, with a clock the test sets. The
// clock starts at the real time, since the store stamps its rows with that.
type fixture struct {
	path string
	now  time.Time
}

func newFixture(t *testing.T) *fixture {
	return &fixture{path: filepath.Join(t.TempDir(), "usage.db"), now: time.Now()}
}

func (f *fixture) server(t testing.TB) *mcptool.Server {
	t.Helper()
	s, err := newServer(&service{path: f.path, now: func() time.Time { return f.now }}, "test")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (f *fixture) write(t *testing.T, fn func(store.Store)) {
	t.Helper()
	st, err := store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fn(st)
}

func (f *fixture) add(t *testing.T, recs ...model.PricedRecord) {
	t.Helper()
	f.write(t, func(st store.Store) {
		if _, err := st.Upsert(recs); err != nil {
			t.Fatal(err)
		}
		if err := st.RecordIngestRun(0); err != nil {
			t.Fatal(err)
		}
	})
}

func usageAt(id string, ts time.Time, project string, usd float64) model.PricedRecord {
	return model.PricedRecord{
		UsageRecord: model.UsageRecord{MessageID: id, Timestamp: ts, Source: model.SourceCode, Entrypoint: "cli",
			SessionID: "s-" + id, Project: project, Model: "claude-opus-5",
			Usage: model.Usage{InputTokens: 10, OutputTokens: 5, CacheReadInputTokens: 100, CacheCreation1h: 7, CacheCreation5m: 3}},
		Cost: model.Cost{ListPriceUSD: usd},
	}
}

func ask[T any](t *testing.T, c *client.Client, name, args string) T {
	t.Helper()
	r := tooltest.Call(t, c, name, args)
	if r.IsError {
		e, _ := tooltest.ToolError(r)
		t.Fatalf("%s %s: %v", name, args, e)
	}
	var b struct{ Text string }
	if err := json.Unmarshal(r.Content[0], &b); err != nil {
		t.Fatal(err)
	}
	var v T
	if err := json.Unmarshal([]byte(b.Text), &v); err != nil {
		t.Fatalf("%s: %v in %s", name, err, b.Text)
	}
	return v
}

func wantError(t *testing.T, c *client.Client, name, args, code, argument string) *mcptool.Error {
	t.Helper()
	e, ok := tooltest.ToolError(tooltest.Call(t, c, name, args))
	if !ok {
		t.Errorf("%s %s: no tool error, want %s", name, args, code)
		return &mcptool.Error{}
	}
	if e.Code != code {
		t.Errorf("%s %s: %v, want %s", name, args, e, code)
	}
	if got, _ := e.Details["argument"].(string); got != argument {
		t.Errorf("%s %s: argument %q, want %q", name, args, got, argument)
	}
	return e
}

func TestProtocolAndSchemas(t *testing.T) {
	f := newFixture(t)
	tooltest.ProbeMatrix(t, f.server)
	s := f.server(t)
	tooltest.SchemaContract(t, s, tooltest.Contract{})
	for _, tl := range s.Tools() {
		if !strings.Contains(string(tl.Annotations), `"readOnlyHint":true`) {
			t.Errorf("%s is not marked read-only", tl.Name)
		}
	}
}

// Reading before anything was ingested is an answer about that, and creates
// nothing. The server goes on and sees the store once it is there, and again
// after it was replaced.
func TestStoreComesGoesAndIsReplaced(t *testing.T) {
	f := newFixture(t)
	c := tooltest.Open(t, f.server)
	for _, name := range []string{"get_summary", "get_report", "get_limits"} {
		wantError(t, c, name, `{}`, CodeNoData, "")
	}
	if es, _ := os.ReadDir(filepath.Dir(f.path)); len(es) != 0 {
		t.Errorf("reading created %v", es)
	}
	if r := tooltest.Call(t, c, "get_usage", `{}`); r.IsError {
		t.Error("the manual needs no store")
	}

	f.add(t, usageAt("a", f.now.Add(-time.Minute), "/p", 1))
	if got := ask[summaryAnswer](t, c, "get_summary", `{"since":"1d"}`); got.Records != 1 {
		t.Errorf("after the first ingest: %d records", got.Records)
	}
	if err := os.Remove(f.path); err != nil {
		t.Fatal(err)
	}
	f.add(t, usageAt("b", f.now.Add(-time.Minute), "/p", 1), usageAt("c", f.now.Add(-time.Minute), "/p", 1))
	if got := ask[summaryAnswer](t, c, "get_summary", `{"since":"1d"}`); got.Records != 2 {
		t.Errorf("after the store was replaced: %d records", got.Records)
	}

	if err := os.WriteFile(f.path, []byte("not a database at all, only some text here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if e := wantError(t, c, "get_summary", `{}`, CodeStoreUnreadable, ""); !e.Retryable {
		t.Error("an unreadable store should be worth another call")
	}
}

func TestSummary(t *testing.T) {
	f := newFixture(t)
	f.now = time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC)
	midnight := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	cowork := usageAt("cowork", midnight, "/q", 0.5)
	cowork.Source = model.SourceCowork
	f.add(t,
		usageAt("old", midnight.AddDate(-1, 0, 0), "/p", 100),
		usageAt("yesterday", midnight.Add(-time.Second), "/p", 10),
		usageAt("first", midnight, "/p", 0.1), usageAt("second", f.now, "/p", 0.2), cowork,
	)
	c := tooltest.Open(t, f.server)

	got := ask[summaryAnswer](t, c, "get_summary", `{"tz":"utc","compare_previous":true}`)
	if *got.Since != "2026-12-17T00:00:00Z" || *got.Until != "2026-12-17T15:00:00Z" || got.TZ != "UTC" {
		t.Errorf("period = %s → %s (%s)", *got.Since, *got.Until, got.TZ)
	}
	if got.Records != 3 || got.TotalUSD != 0.8 || got.InputTokens != 30 || got.CacheTokens != 330 {
		t.Errorf("summary = %+v", got.Summary)
	}
	if p := got.Previous; p == nil || *p.Until != "2026-12-16T23:59:59Z" || *p.Since != "2026-12-16T08:59:59Z" || p.Records != 1 || p.CostUSD != 10 {
		t.Errorf("previous = %+v", p)
	}
	if got.CostBasis != costBasis {
		t.Errorf("cost_basis = %q", got.CostBasis)
	}

	all := ask[summaryAnswer](t, c, "get_summary", `{"since":"all","tz":"utc"}`)
	if all.Since != nil || all.Records != 5 || all.Previous != nil {
		t.Errorf("all: since=%v records=%d previous=%v", all.Since, all.Records, all.Previous)
	}
	if one := ask[summaryAnswer](t, c, "get_summary", `{"source":"cowork","tz":"utc","project":"q","model":"opus","entrypoint":"cli"}`); one.Records != 1 {
		t.Errorf("filtered: %+v", one.Summary)
	}
	if day := ask[summaryAnswer](t, c, "get_summary", `{"since":"2026-12-16","until":"2026-12-16","tz":"utc"}`); day.Records != 1 || *day.Until != "2026-12-16T23:59:59Z" {
		t.Errorf("one day: %+v until %s", day.Summary, *day.Until)
	}
}

// Every row is on exactly one page, the totals are over all of them, and the
// numbers are the ones the CLI's own roll-up gives.
func TestReportPaging(t *testing.T) {
	f := newFixture(t)
	var recs []model.PricedRecord
	for i := range 23 {
		recs = append(recs, usageAt(fmt.Sprint(i), f.now.Add(-time.Duration(i+1)*time.Hour), fmt.Sprintf("/p%02d|x", i%12), float64(i%5)+0.1))
	}
	f.add(t, recs...)
	c := tooltest.Open(t, f.server)

	first := ask[reportAnswer](t, c, "get_report", `{"group_by":["project","model"],"limit":5}`)
	if first.Sort != "cost" || first.TotalRows != 12 || len(first.Rows) != 5 || first.NextOffset == nil || *first.NextOffset != 5 {
		t.Fatalf("first page = %+v", first)
	}
	seen := map[string]bool{}
	var sum amounts
	page := first
	for {
		for _, r := range page.Rows {
			if seen[r.Keys["project"]] {
				t.Errorf("%s came twice", r.Keys["project"])
			}
			seen[r.Keys["project"]] = true
			sum.add(aggregate.Row{Records: r.Records, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens,
				CacheReadTokens: r.CacheReadTokens, CacheWriteTokens: r.CacheWriteTokens, CacheTokens: r.CacheTokens, CostUSD: r.CostUSD})
		}
		if page.RowsID != first.RowsID || page.Totals != first.Totals {
			t.Errorf("page at %d: id %s totals %+v", page.Offset, page.RowsID, page.Totals)
		}
		if page.NextOffset == nil {
			break
		}
		page = ask[reportAnswer](t, c, "get_report", fmt.Sprintf(`{"group_by":["project","model"],"limit":5,"offset":%d,"since":%q,"until":%q}`,
			*page.NextOffset, *first.Since, *first.Until))
	}
	sum.CostUSD = usd(sum.CostUSD)
	if len(seen) != 12 || sum != first.Totals {
		t.Errorf("walked %d rows summing to %+v, want %+v", len(seen), sum, first.Totals)
	}

	if past := ask[reportAnswer](t, c, "get_report", `{"offset":999}`); len(past.Rows) != 0 || past.Rows == nil || past.NextOffset != nil || past.TotalRows == 0 {
		t.Errorf("past the end = %+v", past)
	}

	// A record ingested between two pages changes the id, though the period is
	// the same.
	f.add(t, usageAt("late", f.now.Add(-90*time.Minute), "/p00|x", 50))
	again := ask[reportAnswer](t, c, "get_report", fmt.Sprintf(`{"group_by":["project","model"],"since":%q,"until":%q}`, *first.Since, *first.Until))
	if again.RowsID == first.RowsID {
		t.Error("the rows changed and rows_id did not")
	}
	if again.Rows[0].Keys["project"] != "/p00|x" {
		t.Errorf("a path holding the separator came back as %q", again.Rows[0].Keys["project"])
	}
}

func TestReportDefaults(t *testing.T) {
	f := newFixture(t)
	f.now = time.Date(2026, 12, 17, 15, 0, 0, 0, time.UTC)
	f.add(t, usageAt("a", f.now.AddDate(0, 0, -2), "/p", 1), usageAt("b", f.now, "/p", 2), usageAt("out", f.now.AddDate(0, 0, -8), "/p", 4))
	c := tooltest.Open(t, f.server)
	got := ask[reportAnswer](t, c, "get_report", `{"tz":"utc"}`)
	var days []string
	for _, r := range got.Rows {
		days = append(days, r.Keys["day"])
	}
	if got.Sort != "key" || !reflect.DeepEqual(got.GroupBy, []string{"day"}) || !reflect.DeepEqual(days, []string{"2026-12-15", "2026-12-17"}) {
		t.Errorf("defaults = %s by %v: %v", got.Sort, got.GroupBy, days)
	}
	if *got.Since != "2026-12-10T15:00:00Z" {
		t.Errorf("since = %s, want 7 days back", *got.Since)
	}
}

func TestRefusedArguments(t *testing.T) {
	f := newFixture(t)
	f.add(t)
	c := tooltest.Open(t, f.server)
	for _, tc := range []struct{ tool, args, argument string }{
		{"get_summary", `{"since":"-5d"}`, "since"},
		{"get_summary", `{"since":"2999-01-01"}`, "since"},
		{"get_summary", `{"since":"soon"}`, "since"},
		{"get_summary", `{"since":"today","until":"2020-01-01"}`, "until"},
		{"get_summary", `{"since":"all","until":"1960-01-01"}`, "until"},
		{"get_summary", `{"until":"all"}`, "until"},
		{"get_summary", `{"tz":"Nowhere/X"}`, "tz"},
		{"get_summary", `{"source":"web"}`, "source"},
		{"get_summary", `{"since":"all","compare_previous":true}`, "compare_previous"},
		{"get_summary", `{"projct":"x"}`, "projct"},
		{"get_summary", `{"since":7}`, "since"},
		{"get_report", `{"group_by":[]}`, "group_by"},
		{"get_report", `{"group_by":["day","day"]}`, "group_by"},
		{"get_report", `{"group_by":["host"]}`, "group_by"},
		{"get_report", `{"sort":"size"}`, "sort"},
		{"get_report", `{"limit":0}`, "limit"},
		{"get_report", `{"limit":201}`, "limit"},
		{"get_report", `{"offset":-1}`, "offset"},
		{"get_limits", `{"tz":"utc"}`, "tz"},
	} {
		wantError(t, c, tc.tool, tc.args, mcptool.CodeInvalidArguments, tc.argument)
	}
}

// The limit bounds the rows, not the length of a path in them.
func TestResponseTooLarge(t *testing.T) {
	f := newFixture(t)
	var recs []model.PricedRecord
	for i := range 100 {
		recs = append(recs, usageAt(fmt.Sprint(i), f.now.Add(-time.Minute), fmt.Sprintf("/%03d/%s", i, strings.Repeat("d", 4000)), 1))
	}
	f.add(t, recs...)
	c := tooltest.Open(t, f.server)
	wantError(t, c, "get_report", `{"group_by":["project"],"limit":100}`, CodeTooLarge, "")
	if got := ask[reportAnswer](t, c, "get_report", `{"group_by":["project"],"limit":10}`); len(got.Rows) != 10 {
		t.Errorf("a smaller page has %d rows", len(got.Rows))
	}
}

func TestFreshnessNote(t *testing.T) {
	f := newFixture(t)
	c := tooltest.Open(t, f.server)
	summary := func() data { t.Helper(); return ask[summaryAnswer](t, c, "get_summary", `{"since":"all"}`).Data }

	f.write(t, func(store.Store) {}) // created, nothing ingested
	if d := summary(); d.LastIngestAt != nil || d.NewestRecordAt != nil || d.Note == "" {
		t.Errorf("never ingested: %+v", d)
	}
	f.add(t, usageAt("a", f.now.Add(-time.Hour), "/p", 1))
	if d := summary(); d.LastIngestAt == nil || d.NewestRecordAt == nil || d.Note != "" {
		t.Errorf("just ingested: %+v", d)
	}
	f.write(t, func(st store.Store) {
		if err := st.RecordIngestRun(2); err != nil {
			t.Fatal(err)
		}
	})
	if d := summary(); !strings.Contains(d.Note, "2 file(s)") {
		t.Errorf("skipped files: %+v", d)
	}
	f.now = f.now.Add(staleAfter + time.Minute)
	if d := summary(); !strings.Contains(d.Note, "31 minutes ago") {
		t.Errorf("stale: %+v", d)
	}
	f.now = f.now.Add(72 * time.Hour)
	if d := summary(); !strings.Contains(d.Note, "3 days ago") {
		t.Errorf("long stale: %+v", d)
	}
}

func TestLimits(t *testing.T) {
	f := newFixture(t)
	f.add(t)
	c := tooltest.Open(t, f.server)
	none := ask[limitsAnswer](t, c, "get_limits", `{}`)
	if none.Calibrated || none.HowTo == "" || none.Status != nil || none.Events != nil {
		t.Errorf("uncalibrated = %+v", none)
	}

	observed := f.now.Add(-time.Hour)
	f.write(t, func(st store.Store) {
		if _, err := st.Upsert([]model.PricedRecord{usageAt("a", observed.Add(-time.Hour), "/p", 10)}); err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddCalibration(model.Calibration{ObservedAt: observed, ResetsAt: f.now.AddDate(0, 0, 3), Window: limits.WindowWeekly, Utilization: 30, Source: "manual"}); err != nil {
			t.Fatal(err)
		}
		var evs []model.LimitEvent
		for i := range 12 {
			evs = append(evs, model.LimitEvent{UUID: fmt.Sprint(i), Timestamp: observed.Add(time.Duration(i) * time.Minute), Status: 429, Source: model.SourceCode, RateLimitsJSON: `{"secretish":1}`})
		}
		if _, err := st.UpsertLimitEvents(evs); err != nil {
			t.Fatal(err)
		}
	})
	r := tooltest.Call(t, c, "get_limits", `{}`)
	if strings.Contains(string(r.Content[0]), "secretish") {
		t.Error("the raw rate-limit payload is in the answer")
	}
	got := ask[limitsAnswer](t, c, "get_limits", `{}`)
	if !got.Calibrated || got.Status.Caps.CostUSD != 33.333333 || got.Status.Consumed.CostUSD != 10 {
		t.Errorf("status = %+v", got.Status)
	}
	if got.Events.InWindow != 12 || len(got.Events.Newest) != maxEvents {
		t.Fatalf("events = %+v", got.Events)
	}
	if first := got.Events.Newest[0]; *first.Timestamp != observed.Add(11*time.Minute).Format(time.RFC3339) {
		t.Errorf("newest event first: got %s", *first.Timestamp)
	}

	// The same numbers as `limits --json`.
	var want query.Limits
	if err := store.View(context.Background(), f.path, func(r store.Reader) (err error) { want, err = query.WeeklyLimits(r, f.now); return }); err != nil {
		t.Fatal(err)
	}
	if got.Status.UtilizationCostPct != want.Status.UtilizationCostPct || got.Status.Remaining.Tokens != want.Status.Remaining.Tokens || !got.Status.WindowEnd.Equal(want.Status.WindowEnd) {
		t.Errorf("got %+v\nCLI %+v", got.Status, want.Status)
	}
}
