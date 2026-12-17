package aggregate

import (
	"reflect"
	"testing"
	"time"

	"github.com/nlink-jp/claude-usage-lens/core/model"
)

func grouped(project, mdl string, usd float64) model.PricedRecord {
	return model.PricedRecord{
		UsageRecord: model.UsageRecord{Timestamp: time.Unix(1_770_000_000, 0), Project: project, Model: mdl,
			Usage: model.Usage{InputTokens: 1, CacheReadInputTokens: 2, CacheCreation1h: 3}},
		Cost: model.Cost{ListPriceUSD: usd},
	}
}

// Two buckets whose joined key is the same stay two.
func TestGroupBy_KeepsValuesApart(t *testing.T) {
	recs := []model.PricedRecord{grouped("/a|b", "c", 1), grouped("/a", "b|c", 2), grouped("/a|b", "c", 4)}
	dims := []Dimension{ByProject, ByModel}
	got := GroupBy(recs, dims, time.UTC)
	if len(got) != 2 {
		t.Fatalf("got %d groups, want 2: %+v", len(got), got)
	}
	if !reflect.DeepEqual(got[0].Values, []string{"/a", "b|c"}) || got[0].CostUSD != 2 {
		t.Errorf("first = %+v", got[0])
	}
	if !reflect.DeepEqual(got[1].Values, []string{"/a|b", "c"}) || got[1].CostUSD != 5 || got[1].Records != 2 || got[1].CacheTokens != 10 {
		t.Errorf("second = %+v", got[1])
	}
}

// Where no value holds a "|", it is Aggregate with the key split.
func TestGroupBy_AgreesWithAggregate(t *testing.T) {
	recs := []model.PricedRecord{grouped("/b", "x", 1), grouped("/a", "x", 2), grouped("/b", "y", 4), grouped("/b", "x", 8)}
	dims := []Dimension{ByDay, ByProject, ByModel}
	rows, err := Aggregate(recs, dims, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	groups := GroupBy(recs, dims, time.UTC)
	if len(groups) != len(rows) {
		t.Fatalf("%d groups, %d rows", len(groups), len(rows))
	}
	for i := range rows {
		if groups[i].Row != rows[i] {
			t.Errorf("group %d = %+v, row = %+v", i, groups[i].Row, rows[i])
		}
	}
}

func TestSortGroups(t *testing.T) {
	recs := []model.PricedRecord{grouped("/a", "x", 1), grouped("/b", "x", 3), grouped("/c", "x", 3), grouped("/d", "x", 2)}
	order := func(by string) (out string) {
		gs := GroupBy(recs, []Dimension{ByProject}, time.UTC)
		if err := SortGroups(gs, by); err != nil {
			t.Fatal(err)
		}
		for _, g := range gs {
			out += g.Values[0]
		}
		return out
	}
	if got := order("cost"); got != "/b/c/d/a" {
		t.Errorf("by cost: %s, want the tie ordered by its value", got)
	}
	if got := order("key"); got != "/a/b/c/d" {
		t.Errorf("by key: %s", got)
	}
	if err := SortGroups(nil, "size"); err == nil {
		t.Error("an unknown metric must be an error")
	}
}
