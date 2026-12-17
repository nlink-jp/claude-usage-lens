package aggregate

import (
	"testing"
	"time"

	"github.com/nlink-jp/claude-usage-lens/core/model"
)

func rec(model_ string, ts time.Time, in, out int64, usd float64) model.PricedRecord {
	return model.PricedRecord{
		UsageRecord: model.UsageRecord{
			Timestamp: ts,
			Model:     model_,
			Usage:     model.Usage{InputTokens: in, OutputTokens: out, CacheReadInputTokens: 5, CacheCreation1h: 3, CacheCreation5m: 2},
		},
		Cost: model.Cost{ListPriceUSD: usd},
	}
}

func TestAggregate_ByModel(t *testing.T) {
	day := time.Date(2026, 7, 5, 12, 0, 0, 0, time.UTC)
	recs := []model.PricedRecord{
		rec("claude-opus-4-8", day, 100, 50, 1.0),
		rec("claude-opus-4-8", day, 200, 60, 2.0),
		rec("claude-haiku-4-5", day, 10, 5, 0.1),
	}
	rows, err := Aggregate(recs, []Dimension{ByModel}, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2", len(rows))
	}
	// Sorted by key: claude-haiku-4-5 before claude-opus-4-8.
	if rows[0].Key != "claude-haiku-4-5" || rows[1].Key != "claude-opus-4-8" {
		t.Fatalf("rows not key-sorted: %q, %q", rows[0].Key, rows[1].Key)
	}
	opus := rows[1]
	if opus.Records != 2 || opus.InputTokens != 300 || opus.OutputTokens != 110 {
		t.Errorf("opus aggregation wrong: %+v", opus)
	}
	if opus.CostUSD != 3.0 {
		t.Errorf("opus cost = %v, want 3.0", opus.CostUSD)
	}
	if opus.CacheReadTokens != 10 || opus.CacheWriteTokens != 10 || opus.CacheTokens != 20 {
		t.Errorf("opus cache split wrong: %+v", opus)
	}
}

func TestAggregate_MultiDimAndDay(t *testing.T) {
	d1 := time.Date(2026, 7, 5, 1, 0, 0, 0, time.UTC)
	d2 := time.Date(2026, 7, 6, 1, 0, 0, 0, time.UTC)
	recs := []model.PricedRecord{
		rec("claude-opus-4-8", d1, 1, 1, 0.1),
		rec("claude-opus-4-8", d2, 1, 1, 0.1),
	}
	rows, err := Aggregate(recs, []Dimension{ByDay, ByModel}, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2 (two days)", len(rows))
	}
	if rows[0].Key != "2026-07-05|claude-opus-4-8" {
		t.Errorf("composite key wrong: %q", rows[0].Key)
	}
}

func TestAggregate_WeekAndMonth(t *testing.T) {
	// 2026-07-05 is ISO week 27; 2026-08-01 is month 2026-08.
	recs := []model.PricedRecord{
		rec("claude-opus-4-8", time.Date(2026, 7, 5, 0, 0, 0, 0, time.UTC), 1, 1, 0.1),
		rec("claude-opus-4-8", time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), 1, 1, 0.2),
	}
	wk, _ := Aggregate(recs, []Dimension{ByWeek}, time.UTC)
	if len(wk) != 2 || wk[0].Key != "2026-W27" {
		t.Errorf("week bucket wrong: %+v", wk)
	}
	mo, _ := Aggregate(recs, []Dimension{ByMonth}, time.UTC)
	if len(mo) != 2 || mo[0].Key != "2026-07" || mo[1].Key != "2026-08" {
		t.Errorf("month bucket wrong: %+v", mo)
	}
}

func TestSortRows(t *testing.T) {
	rows := []Row{
		{Key: "a", CostUSD: 1, Records: 30},
		{Key: "b", CostUSD: 3, Records: 10},
		{Key: "c", CostUSD: 2, Records: 20},
	}
	if err := SortRows(rows, "cost"); err != nil {
		t.Fatal(err)
	}
	if rows[0].Key != "b" || rows[1].Key != "c" || rows[2].Key != "a" {
		t.Errorf("cost desc sort wrong: %v %v %v", rows[0].Key, rows[1].Key, rows[2].Key)
	}
	if err := SortRows(rows, "key"); err != nil {
		t.Fatal(err)
	}
	if rows[0].Key != "a" {
		t.Errorf("key asc sort wrong: %v", rows[0].Key)
	}
	if err := SortRows(rows, "bogus"); err == nil {
		t.Error("expected error for unknown sort key")
	}
}

func TestSummarize(t *testing.T) {
	d1 := time.Date(2026, 7, 4, 10, 0, 0, 0, time.UTC)
	d2 := time.Date(2026, 7, 5, 10, 0, 0, 0, time.UTC)
	recs := []model.PricedRecord{
		rec("claude-opus-4-8", d1, 10, 10, 100.0),
		rec("claude-opus-4-8", d1, 10, 10, 100.0), // 7/4 total 200
		rec("claude-opus-4-8", d2, 10, 10, 40.0),  // 7/5 total 40
	}
	s := Summarize(recs, time.UTC)
	if s.ActiveDays != 2 || s.FirstDay != "2026-07-04" || s.LastDay != "2026-07-05" {
		t.Errorf("period wrong: %+v", s)
	}
	if s.TotalUSD != 240.0 || s.DailyAvgUSD != 120.0 {
		t.Errorf("totals wrong: total=%v avg=%v", s.TotalUSD, s.DailyAvgUSD)
	}
	if s.PeakDay != "2026-07-04" || s.PeakUSD != 200.0 {
		t.Errorf("peak wrong: %v %v", s.PeakDay, s.PeakUSD)
	}
	if s.Projection30USD != 3600.0 { // 120 * 30
		t.Errorf("projection wrong: %v", s.Projection30USD)
	}
	if s.UnpricedRecords != 0 || len(s.UnpricedModels) != 0 || s.UnpricedModels == nil {
		t.Errorf("priced records must report an empty (non-nil) unpriced set: %+v", s)
	}
}

// A $0 Claude Code turn that carries tokens is "unpriced" — its model was not
// in the rate table when it was ingested. Cowork rows, "<synthetic>", and
// token-less rows are not.
func TestSummarize_Unpriced(t *testing.T) {
	day := time.Date(2026, 9, 2, 10, 0, 0, 0, time.UTC)
	withSource := func(r model.PricedRecord, src model.Source) model.PricedRecord {
		r.Source = src
		return r
	}
	recs := []model.PricedRecord{
		withSource(rec("claude-fable-5-1", day, 10, 10, 0), model.SourceCode),                                                       // unpriced
		withSource(rec("claude-fable-5-1", day, 10, 10, 0), model.SourceCode),                                                       // unpriced
		withSource(rec("claude-future-9", day, 10, 10, 0), model.SourceCode),                                                        // unpriced, other model
		withSource(rec("claude-fable-5", day, 10, 10, 1.5), model.SourceCode),                                                       // priced
		withSource(rec("claude-fable-5-1", day, 10, 10, 0), model.SourceCowork),                                                     // cowork: audited, never unpriced
		withSource(rec(model.SyntheticModel, day, 10, 10, 0), model.SourceCode),                                                     // synthetic: legitimately free
		withSource(model.PricedRecord{UsageRecord: model.UsageRecord{Timestamp: day, Model: "claude-fable-5-1"}}, model.SourceCode), // no tokens
	}
	s := Summarize(recs, time.UTC)
	if s.UnpricedRecords != 3 {
		t.Errorf("unpriced records = %d, want 3", s.UnpricedRecords)
	}
	if s.UnpricedModels["claude-fable-5-1"] != 2 || s.UnpricedModels["claude-future-9"] != 1 || len(s.UnpricedModels) != 2 {
		t.Errorf("unpriced models = %v, want fable-5-1:2 future-9:1", s.UnpricedModels)
	}
	if s.Records != len(recs) {
		t.Errorf("records = %d, want %d (unpriced rows still count toward totals)", s.Records, len(recs))
	}
}

func TestParseDimensions(t *testing.T) {
	got, err := ParseDimensions("day,model")
	if err != nil || len(got) != 2 || got[0] != ByDay || got[1] != ByModel {
		t.Fatalf("ParseDimensions(day,model) = %v, %v", got, err)
	}
	if _, err := ParseDimensions("bogus"); err == nil {
		t.Error("expected error for unknown dimension")
	}
	if got, _ := ParseDimensions(""); len(got) != 1 || got[0] != ByDay {
		t.Errorf("empty should default to day, got %v", got)
	}
}

func TestIsTimeDimension(t *testing.T) {
	for _, d := range []Dimension{ByHour, ByDay, ByWeek, ByMonth} {
		if !IsTimeDimension(d) {
			t.Errorf("IsTimeDimension(%q) = false, want true", d)
		}
	}
	for _, d := range []Dimension{BySession, ByProject, ByModel, ByEntrypoint} {
		if IsTimeDimension(d) {
			t.Errorf("IsTimeDimension(%q) = true, want false", d)
		}
	}
}

func TestDenseTimeRows_ByDay_FillsGaps(t *testing.T) {
	rows := []Row{
		{Key: "2026-07-01", Records: 3, CostUSD: 10},
		{Key: "2026-07-03", Records: 1, CostUSD: 5},
	}
	start := time.Date(2026, 7, 1, 8, 0, 0, 0, time.UTC) // truncates to 07-01
	end := time.Date(2026, 7, 4, 23, 0, 0, 0, time.UTC)
	got := DenseTimeRows(rows, ByDay, start, end, time.UTC)

	wantKeys := []string{"2026-07-01", "2026-07-02", "2026-07-03", "2026-07-04"}
	if len(got) != len(wantKeys) {
		t.Fatalf("got %d rows, want %d: %+v", len(got), len(wantKeys), got)
	}
	for i, k := range wantKeys {
		if got[i].Key != k {
			t.Fatalf("row %d key = %q, want %q", i, got[i].Key, k)
		}
	}
	// Existing rows preserved.
	if got[0].CostUSD != 10 || got[2].CostUSD != 5 {
		t.Fatalf("existing rows not preserved: %+v", got)
	}
	// Filled rows are zero-cost, zero-record.
	if got[1].CostUSD != 0 || got[1].Records != 0 || got[3].CostUSD != 0 {
		t.Fatalf("gap rows not zero: %+v", []Row{got[1], got[3]})
	}
}

func TestDenseTimeRows_PreservesUnknown(t *testing.T) {
	rows := []Row{
		{Key: "2026-07-02", CostUSD: 1},
		{Key: "unknown", CostUSD: 9},
	}
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 7, 2, 0, 0, 0, 0, time.UTC)
	got := DenseTimeRows(rows, ByDay, start, end, time.UTC)

	// Expect 07-01 (zero), 07-02 (kept), unknown (kept, sorted last).
	if len(got) != 3 {
		t.Fatalf("got %d rows, want 3: %+v", len(got), got)
	}
	if got[2].Key != "unknown" || got[2].CostUSD != 9 {
		t.Fatalf("unknown row not preserved/last: %+v", got)
	}
}

func TestDenseTimeRows_NonTimeDimension_Unchanged(t *testing.T) {
	rows := []Row{{Key: "claude-opus-4-8", CostUSD: 3}}
	got := DenseTimeRows(rows, ByModel, time.Now().UTC().Add(-time.Hour), time.Now().UTC(), time.UTC)
	if len(got) != 1 || got[0].Key != "claude-opus-4-8" {
		t.Fatalf("non-time dim should be unchanged, got %+v", got)
	}
}

func TestDenseTimeRows_EndBeforeStart_Unchanged(t *testing.T) {
	rows := []Row{{Key: "2026-07-02", CostUSD: 1}}
	start := time.Date(2026, 7, 5, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	got := DenseTimeRows(rows, ByDay, start, end, time.UTC)
	if len(got) != 1 {
		t.Fatalf("end<start should be unchanged, got %+v", got)
	}
}

func TestDenseTimeRows_ByHour(t *testing.T) {
	rows := []Row{{Key: "2026-07-05 09h", CostUSD: 2}}
	start := time.Date(2026, 7, 5, 9, 30, 0, 0, time.UTC) // truncates to 09h
	end := time.Date(2026, 7, 5, 11, 0, 0, 0, time.UTC)
	got := DenseTimeRows(rows, ByHour, start, end, time.UTC)
	want := []string{"2026-07-05 09h", "2026-07-05 10h", "2026-07-05 11h"}
	if len(got) != 3 {
		t.Fatalf("got %d rows, want 3: %+v", len(got), got)
	}
	for i, k := range want {
		if got[i].Key != k {
			t.Fatalf("row %d = %q, want %q", i, got[i].Key, k)
		}
	}
}

func TestAggregate_TimezoneBuckets(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Skip("tzdata unavailable:", err)
	}
	// 2026-07-05 22:00 UTC == 2026-07-06 07:00 JST → different day buckets.
	ts := time.Date(2026, 7, 5, 22, 0, 0, 0, time.UTC)
	recs := []model.PricedRecord{rec("claude-opus-4-8", ts, 1, 1, 1.0)}

	utc, _ := Aggregate(recs, []Dimension{ByDay}, time.UTC)
	if len(utc) != 1 || utc[0].Key != "2026-07-05" {
		t.Errorf("UTC day = %+v, want 2026-07-05", utc)
	}
	jst, _ := Aggregate(recs, []Dimension{ByDay}, tokyo)
	if len(jst) != 1 || jst[0].Key != "2026-07-06" {
		t.Errorf("JST day = %+v, want 2026-07-06", jst)
	}
}

func TestDenseTimeRows_LocalDays(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Skip("tzdata unavailable:", err)
	}
	// 07-05 12:00 UTC = 07-05 21:00 JST; 07-06 12:00 UTC = 07-06 21:00 JST
	// → JST days 07-05 and 07-06; the 07-05 gap is filled.
	start := time.Date(2026, 7, 5, 12, 0, 0, 0, time.UTC)
	end := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC)
	got := DenseTimeRows([]Row{{Key: "2026-07-06", CostUSD: 1}}, ByDay, start, end, tokyo)
	if len(got) != 2 || got[0].Key != "2026-07-05" || got[1].Key != "2026-07-06" {
		t.Fatalf("JST dense days = %+v, want [2026-07-05(zero) 2026-07-06]", got)
	}
	if got[0].CostUSD != 0 || got[1].CostUSD != 1 {
		t.Fatalf("JST dense values wrong: %+v", got)
	}
}

// The series begins and ends with the days asked for, also where the clocks
// skip a midnight inside it or at its start.
func TestDenseTimeRows_WithoutAMidnight(t *testing.T) {
	loc, err := time.LoadLocation("America/Santiago") // 2026-09-06 begins at 01:00
	if err != nil {
		t.Skip("no tzdata")
	}
	for _, from := range []int{5, 6} {
		rows := DenseTimeRows(nil, ByDay, time.Date(2026, 9, from, 12, 0, 0, 0, loc), time.Date(2026, 9, 8, 9, 0, 0, 0, loc), loc)
		if len(rows) != 9-from || rows[0].Key != time.Date(2026, 9, from, 12, 0, 0, 0, loc).Format("2006-01-02") || rows[len(rows)-1].Key != "2026-09-08" {
			t.Errorf("from the %dth: %+v", from, rows)
		}
	}
	// Half an hour at a time: the last hour is there though the steps no longer
	// fall on the hour.
	lh, err := time.LoadLocation("Australia/Lord_Howe") // 2026-10-04 02:00 becomes 02:30
	if err != nil {
		t.Skip("no tzdata")
	}
	rows := DenseTimeRows(nil, ByHour, time.Date(2026, 10, 4, 1, 0, 0, 0, lh), time.Date(2026, 10, 4, 5, 10, 0, 0, lh), lh)
	if len(rows) != 5 || rows[4].Key != "2026-10-04 05h" {
		t.Errorf("hours = %+v", rows)
	}
}

// A date the zone left out does not stop the series.
func TestDenseTimeRows_PastADateThatNeverWas(t *testing.T) {
	loc, err := time.LoadLocation("Pacific/Apia") // no 2011-12-30
	if err != nil {
		t.Skip("no tzdata")
	}
	done := make(chan []Row, 1)
	go func() {
		done <- DenseTimeRows(nil, ByDay, time.Date(2011, 12, 28, 12, 0, 0, 0, loc), time.Date(2012, 1, 2, 12, 0, 0, 0, loc), loc)
	}()
	select {
	case rows := <-done:
		if len(rows) != 5 || rows[1].Key != "2011-12-29" || rows[2].Key != "2011-12-31" {
			t.Errorf("rows = %+v", rows)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("DenseTimeRows did not return")
	}
}
