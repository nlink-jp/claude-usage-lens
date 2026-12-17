package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"testing"
	"time"

	"github.com/nlink-jp/claude-usage-lens/core/model"
)

// useTempStore points the OS data dir at an empty home and fills its store, so
// a command can be run as the CLI runs it.
func useTempStore(t *testing.T, recs []model.PricedRecord) {
	t.Helper()
	home := t.TempDir()
	for _, v := range []string{"HOME", "USERPROFILE", "LOCALAPPDATA", "APPDATA"} {
		t.Setenv(v, home)
	}
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	st, _, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Upsert(recs); err != nil {
		t.Fatal(err)
	}
}

// stdoutOf runs f and returns what it printed.
func stdoutOf(t *testing.T, f func() error) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		var b bytes.Buffer
		_, _ = io.Copy(&b, r)
		done <- b.String()
	}()
	ferr := f()
	os.Stdout = orig
	w.Close()
	out := <-done
	if ferr != nil {
		t.Fatal(ferr)
	}
	return out
}

func at(id string, ts time.Time, usd float64) model.PricedRecord {
	return model.PricedRecord{
		UsageRecord: model.UsageRecord{MessageID: id, Timestamp: ts, Source: model.SourceCode,
			Model: "claude-opus-5", Usage: model.Usage{InputTokens: 1}},
		Cost: model.Cost{ListPriceUSD: usd},
	}
}

// The query includes both ends, so the two periods of --compare must not share
// the boundary second, and must be equally long.
func TestReportCompare_PeriodsDoNotShareTheBoundary(t *testing.T) {
	start := time.Date(2026, 7, 2, 0, 0, 0, 0, time.UTC)
	useTempStore(t, []model.PricedRecord{
		at("before-previous", start.AddDate(0, 0, -1).Add(-time.Second), 1000),
		at("previous-first", start.AddDate(0, 0, -1), 100),
		at("previous-last", start.Add(-time.Second), 10),
		at("current-first", start, 1),
	})
	out := stdoutOf(t, func() error {
		return runReport([]string{"--since", "2026-07-02", "--until", "2026-07-02", "--tz", "utc", "--compare", "--json"})
	})
	var got struct {
		Current, Previous struct {
			Records int     `json:"records"`
			CostUSD float64 `json:"cost_usd"`
		}
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.Current.Records != 1 || got.Current.CostUSD != 1 {
		t.Errorf("current = %+v, want the one record at the boundary", got.Current)
	}
	if got.Previous.Records != 2 || got.Previous.CostUSD != 110 {
		t.Errorf("previous = %+v, want 2 records costing 110", got.Previous)
	}
}
