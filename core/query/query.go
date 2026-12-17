// Package query answers questions about the stored usage: which records a range
// and its filters select, how two periods compare, where the calibrated weekly
// quota stands. The CLI and the MCP server both ask here, so they cannot give
// two answers to one question. It reads a store and never writes one.
package query

import (
	"fmt"
	"strings"

	"github.com/nlink-jp/claude-usage-lens/core/model"
	"github.com/nlink-jp/claude-usage-lens/core/store"
)

// Records is the part of a store that usage totals need.
type Records interface {
	Query(f store.Filter) ([]model.PricedRecord, error)
}

// Filter narrows the records of a range. Zero values mean "all".
type Filter struct {
	Source     model.Source
	Entrypoint string // exact
	Model      string // substring of the model id
	Project    string // substring of the project path
}

// ParseSource maps a source name to its value; "" and "all" mean every source.
func ParseSource(s string) (model.Source, error) {
	switch s {
	case "", "all":
		return "", nil
	case "code":
		return model.SourceCode, nil
	case "cowork":
		return model.SourceCowork, nil
	default:
		return "", fmt.Errorf("bad source %q (want code|cowork|all)", s)
	}
}

// Load returns the records of r that f keeps, ordered by timestamp.
func Load(st Records, r Range, f Filter) ([]model.PricedRecord, error) {
	recs, err := st.Query(store.Filter{Since: r.Since, Until: r.Until, Source: f.Source})
	if err != nil {
		return nil, err
	}
	return apply(recs, f), nil
}

// apply narrows records by the filters the store does not apply itself.
func apply(recs []model.PricedRecord, f Filter) []model.PricedRecord {
	if f.Entrypoint == "" && f.Model == "" && f.Project == "" {
		return recs
	}
	out := make([]model.PricedRecord, 0, len(recs))
	for _, r := range recs {
		if f.Entrypoint != "" && string(r.Entrypoint) != f.Entrypoint {
			continue
		}
		if f.Model != "" && !strings.Contains(r.Model, f.Model) {
			continue
		}
		if f.Project != "" && !strings.Contains(r.Project, f.Project) {
			continue
		}
		out = append(out, r)
	}
	return out
}

// Totals is the sum over a period, as `report --compare` prints it.
type Totals struct {
	Records      int     `json:"records"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CacheTokens  int64   `json:"cache_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}

// Sum totals the records.
func Sum(recs []model.PricedRecord) Totals {
	var t Totals
	for _, r := range recs {
		t.Records++
		t.InputTokens += r.Usage.InputTokens
		t.OutputTokens += r.Usage.OutputTokens
		t.CacheTokens += r.Usage.CacheReadInputTokens + r.Usage.CacheCreation1h + r.Usage.CacheCreation5m
		t.CostUSD += r.Cost.ListPriceUSD
	}
	return t
}

// Comparison is a period beside the equally long one before it. Its JSON form
// is `report --compare --json`, which the GUI reads.
type Comparison struct {
	Current  Totals `json:"current"`
	Previous Totals `json:"previous"`
}
