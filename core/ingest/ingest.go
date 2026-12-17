// Package ingest orchestrates bringing the durable store up to date.
//
// Cost source differs by origin, on purpose:
//   - code (Claude Code): computed from the transcript's message.usage against
//     our pricing table. This is a notional (list-price-equivalent) estimate —
//     the transcript records the visible assistant turns, so internal helper
//     calls (e.g. haiku for titles/summaries) are not counted and replayed/
//     retried turns can be over-counted. Accurate to ~5% in practice.
//   - cowork: taken straight from Cowork's audit.jsonl (Anthropic's own
//     total_cost_usd / modelUsage). This is exact and includes the internal
//     calls the transcript omits.
package ingest

import (
	"errors"
	"fmt"
	"os"

	"github.com/nlink-jp/claude-usage-lens/core/audit"
	"github.com/nlink-jp/claude-usage-lens/core/collect"
	"github.com/nlink-jp/claude-usage-lens/core/cost"
	"github.com/nlink-jp/claude-usage-lens/core/model"
	"github.com/nlink-jp/claude-usage-lens/core/platform"
	"github.com/nlink-jp/claude-usage-lens/core/pricing"
	"github.com/nlink-jp/claude-usage-lens/core/store"
)

// Result summarizes an ingest run.
type Result struct {
	FilesScanned int
	FilesChanged int
	NewRecords   int
	NewEvents    int // rate-limit events newly captured (ADR-0001)
	FileErrors   int

	// UnknownModels counts the code records just ingested whose model is absent
	// from the pricing table, keyed by model id. Such records are stored at $0,
	// so surfacing them is what turns a silent under-count — a model released
	// after this build, e.g. claude-opus-5 before it was priced — into a visible
	// warning. Add the model to pricing.Default and run Reprice to fix history.
	UnknownModels map[string]int
}

// RepriceResult reports a Reprice pass: the store-level totals plus any models
// still missing from the pricing table (those rows stay at $0).
type RepriceResult struct {
	store.RepriceResult
	UnknownModels map[string]int
}

// Reprice recomputes the cost of every stored `code` record against tbl, without
// re-reading any transcript. Ingest is incremental — already-consumed bytes are
// never revisited and Upsert is DO NOTHING — so a pricing-table change otherwise
// applies only to future records. This applies it to the past too, in place, so
// the store's accumulated history (which outlives the source transcripts) does
// not have to be rebuilt from scratch.
//
// Cowork records are left alone: their cost comes from Anthropic's audit.jsonl
// and is exact, not something this table can improve on.
func Reprice(st store.Store, tbl pricing.Table, dryRun bool) (RepriceResult, error) {
	unknown := map[string]int{}
	sr, err := st.RepriceCode(func(rec model.UsageRecord) model.Cost {
		if _, known := tbl.Lookup(rec.Model); !known && model.Billable(rec.Model) {
			unknown[rec.Model]++
		}
		return cost.ComputeRecord(rec, tbl)
	}, dryRun)
	return RepriceResult{RepriceResult: sr, UnknownModels: unknown}, err
}

// Run brings the store up to date from the source roots. sources, when non-nil,
// restricts ingestion to the given source set. host stamps provenance on every
// record. Incremental: only changed files are re-read; upserts are idempotent.
//
// The two sources are independent: a source that fails — its root is there but
// cannot be read, say — does not keep the other from being ingested. The error
// names the source.
func Run(st store.Store, roots platform.Roots, tbl pricing.Table, host string, sources map[model.Source]bool) (Result, error) {
	before, err := st.Freshness()
	if err != nil {
		return Result{}, err
	}
	res, err := runSources(st, roots, tbl, host, sources)
	// Only a run that read both sources says the stored data is current.
	if err == nil && covers(sources, model.SourceCode) && covers(sources, model.SourceCowork) {
		return res, st.RecordIngestRun(res.FileErrors)
	}
	return res, errors.Join(err, st.RecordPartialIngest(before))
}

func runSources(st store.Store, roots platform.Roots, tbl pricing.Table, host string, sources map[model.Source]bool) (Result, error) {
	var res Result
	var errs []error
	if covers(sources, model.SourceCode) {
		if err := ingestCode(st, roots.CodeRoot, tbl, host, &res); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", model.SourceCode, err))
		}
	}
	if covers(sources, model.SourceCowork) {
		if err := ingestCowork(st, roots.CoworkRoot, host, &res); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", model.SourceCowork, err))
		}
	}
	return res, errors.Join(errs...)
}

// covers reports whether a run restricted to sources reads src; nil is no
// restriction.
func covers(sources map[model.Source]bool, src model.Source) bool {
	return sources == nil || sources[src]
}

// ingestCode reads Claude Code transcripts incrementally, dedups, prices against
// the table, and upserts.
func ingestCode(st store.Store, codeRoot string, tbl pricing.Table, host string, res *Result) error {
	files, err := collect.Discover(codeRoot, "")
	if err != nil {
		return err
	}
	for _, f := range files {
		res.FilesScanned++
		offset, _, err := st.IngestState(f.Path)
		if err != nil {
			return err
		}
		recs, events, newOffset, err := collect.ParseFrom(f.Path, offset, f.Source, host)
		if err != nil {
			res.FileErrors++
			continue
		}
		if newOffset == offset && len(recs) == 0 && len(events) == 0 {
			continue
		}
		res.FilesChanged++

		if len(events) > 0 {
			n, err := st.UpsertLimitEvents(events)
			if err != nil {
				return err
			}
			res.NewEvents += n
		}

		deduped := collect.Dedup(recs)
		priced := make([]model.PricedRecord, len(deduped))
		for i, r := range deduped {
			if _, known := tbl.Lookup(r.Model); !known && model.Billable(r.Model) {
				if res.UnknownModels == nil {
					res.UnknownModels = map[string]int{}
				}
				res.UnknownModels[r.Model]++
			}
			priced[i] = model.PricedRecord{UsageRecord: r, Cost: cost.ComputeRecord(r, tbl)}
		}
		n, err := st.Upsert(priced)
		if err != nil {
			return err
		}
		res.NewRecords += n
		if err := st.SetIngestState(f.Path, newOffset, 0, newOffset); err != nil {
			return err
		}
	}
	return nil
}

// ingestCowork reads each audit.jsonl (authoritative cost) and upserts its
// per-(result, model) records. The whole file is re-parsed on any size change;
// idempotency comes from the uuid:model dedup key, so re-parsing is safe.
func ingestCowork(st store.Store, coworkRoot, host string, res *Result) error {
	auditFiles, err := audit.DiscoverFiles(coworkRoot)
	if err != nil {
		return err
	}
	for _, af := range auditFiles {
		res.FilesScanned++
		offset, _, err := st.IngestState(af)
		if err != nil {
			return err
		}
		fi, err := os.Stat(af)
		if err != nil {
			res.FileErrors++
			continue
		}
		size := fi.Size()
		if size == offset {
			continue // unchanged
		}
		res.FilesChanged++

		priced, err := audit.ParseRecords(af, host)
		if err != nil {
			res.FileErrors++
			continue
		}
		n, err := st.Upsert(priced)
		if err != nil {
			return err
		}
		res.NewRecords += n
		if err := st.SetIngestState(af, size, 0, size); err != nil {
			return err
		}
	}
	return nil
}
