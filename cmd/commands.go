package cmd

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/nlink-jp/claude-usage-lens/core/aggregate"
	"github.com/nlink-jp/claude-usage-lens/core/audit"
	"github.com/nlink-jp/claude-usage-lens/core/collect"
	"github.com/nlink-jp/claude-usage-lens/core/config"
	"github.com/nlink-jp/claude-usage-lens/core/cost"
	"github.com/nlink-jp/claude-usage-lens/core/ingest"
	"github.com/nlink-jp/claude-usage-lens/core/model"
	"github.com/nlink-jp/claude-usage-lens/core/platform"
	"github.com/nlink-jp/claude-usage-lens/core/pricing"
	"github.com/nlink-jp/claude-usage-lens/core/store"
)

// --- shared helpers ---

// openStore opens the durable store at the OS-standard data dir.
func openStore() (store.Store, string, error) {
	dataDir, err := platform.DataDir()
	if err != nil {
		return nil, "", err
	}
	dbPath := filepath.Join(dataDir, "usage.db")
	st, err := store.Open(dbPath)
	return st, dbPath, err
}

// configFlags holds the flags every source- or price-aware command shares. They
// are registered together so the precedence (flags > config file > OS defaults)
// is applied identically everywhere rather than re-derived per command.
type configFlags struct {
	path       *string
	codeRoot   *string
	coworkRoot *string
}

// registerConfigFlags adds --config, and (when withRoots) the source-root
// overrides. Commands that only read the store don't take the root flags.
func registerConfigFlags(fs *flag.FlagSet, withRoots bool) *configFlags {
	cf := &configFlags{
		path: fs.String("config", "", "path to config.toml (default: the OS config dir)"),
	}
	if withRoots {
		cf.codeRoot = fs.String("code-root", "", "override the Claude Code source root")
		cf.coworkRoot = fs.String("cowork-root", "", "override the Cowork source root")
	}
	return cf
}

// load reads the config file named by --config (or the default location).
// A missing file is not an error — it just means "no overrides".
func (cf *configFlags) load() (*config.Config, error) {
	cfg, _, _, err := config.Load(*cf.path)
	return cfg, err
}

// roots resolves the effective source roots against the OS-inferred defaults.
func (cf *configFlags) roots(cfg *config.Config) (platform.Roots, error) {
	def, err := platform.SourceRoots()
	if err != nil {
		return def, err
	}
	return resolveRoots(def, cfg, deref(cf.codeRoot), deref(cf.coworkRoot)), nil
}

// resolveRoots applies the documented precedence — flags > config [sources] >
// OS-inferred defaults. Kept pure (defaults passed in) so the precedence is
// testable without touching the filesystem.
func resolveRoots(def platform.Roots, cfg *config.Config, codeFlag, coworkFlag string) platform.Roots {
	roots := cfg.Roots(def)
	if v := strings.TrimSpace(codeFlag); v != "" {
		roots.CodeRoot = v
	}
	if v := strings.TrimSpace(coworkFlag); v != "" {
		roots.CoworkRoot = v
	}
	return roots
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// pricingTable returns the built-in table with the user's [pricing.models]
// overrides applied.
func pricingTable(cfg *config.Config) pricing.Table {
	return cfg.PricingTable(pricing.Default())
}

func sourceValue(s string) (model.Source, error) {
	switch s {
	case "", "all":
		return "", nil
	case "code":
		return model.SourceCode, nil
	case "cowork":
		return model.SourceCowork, nil
	default:
		return "", fmt.Errorf("bad --source %q (want code|cowork|all)", s)
	}
}

// resolveTZ maps a --tz value to a location: "" / "local" → the machine's local
// time, "utc" → UTC, otherwise an IANA name (e.g. "Asia/Tokyo"). Day boundaries
// and "today" are computed in this zone; stored timestamps stay absolute (UTC).
func resolveTZ(s string) (*time.Location, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "local":
		return time.Local, nil
	case "utc":
		return time.UTC, nil
	default:
		loc, err := time.LoadLocation(strings.TrimSpace(s))
		if err != nil {
			return nil, fmt.Errorf("bad --tz %q (want local | utc | an IANA name like Asia/Tokyo)", s)
		}
		return loc, nil
	}
}

// maxRelativeDays bounds "Nd" at a century: far past any record, and small
// enough that the calendar arithmetic cannot overflow.
const maxRelativeDays = 36500

// parseSince interprets an absolute date (YYYY-MM-DD), a relative "Nd", or
// "today", in loc. Empty means unbounded (0).
func parseSince(s string, loc *time.Location) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	now := time.Now().In(loc)
	switch {
	case s == "today":
		y, m, d := now.Date()
		return time.Date(y, m, d, 0, 0, 0, 0, loc).Unix(), nil
	case strings.HasSuffix(s, "d"):
		n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil {
			return 0, fmt.Errorf("bad relative range %q (want e.g. 7d)", s)
		}
		// "-5d" would count forward, into days that have no records yet.
		if n < 0 || n > maxRelativeDays {
			return 0, fmt.Errorf("bad relative range %q (want 0d to %dd, counted back from now)", s, maxRelativeDays)
		}
		return now.AddDate(0, 0, -n).Unix(), nil
	default:
		// An exact instant: RFC3339 (with its own offset), or a local datetime
		// (interpreted in loc). Enables e.g. a weekly-reset boundary.
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.Unix(), nil
		}
		for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04"} {
			if t, err := time.ParseInLocation(layout, s, loc); err == nil {
				return t.Unix(), nil
			}
		}
		t, err := time.ParseInLocation("2006-01-02", s, loc)
		if err != nil {
			return 0, fmt.Errorf("bad --since %q (want YYYY-MM-DD[THH:MM[:SS]] | RFC3339 | Nd | today)", s)
		}
		return t.Unix(), nil
	}
}

// parseUntil is like parseSince but a bare date is treated inclusively (end of day)
// in loc; a datetime is exact.
func parseUntil(s string, loc *time.Location) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, loc); err == nil {
		// By the calendar, not by 24 hours: a day that starts or ends daylight
		// saving is 23 or 25 hours long.
		return t.AddDate(0, 0, 1).Add(-time.Second).Unix(), nil
	}
	return parseSince(s, loc)
}

// --- ingest ---

func runIngest(args []string) error {
	fs := flag.NewFlagSet("ingest", flag.ExitOnError)
	source := fs.String("source", "all", "code|cowork|all")
	cf := registerConfigFlags(fs, true)
	if err := fs.Parse(args); err != nil {
		return err
	}

	var sources map[model.Source]bool
	if sv, err := sourceValue(*source); err != nil {
		return err
	} else if sv != "" {
		sources = map[model.Source]bool{sv: true}
	}

	cfg, err := cf.load()
	if err != nil {
		return err
	}
	roots, err := cf.roots(cfg)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()

	st, dbPath, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()

	res, err := ingest.Run(st, roots, pricingTable(cfg), host, sources)
	if err != nil {
		return err
	}
	fmt.Printf("ingest complete → %s\n", dbPath)
	fmt.Printf("  files scanned: %d\n", res.FilesScanned)
	fmt.Printf("  files changed: %d\n", res.FilesChanged)
	fmt.Printf("  new records:   %d\n", res.NewRecords)
	if res.NewEvents > 0 {
		fmt.Printf("  limit events:  %d (rate-limit hits — see `limits`)\n", res.NewEvents)
	}
	if res.FileErrors > 0 {
		fmt.Printf("  file errors:   %d (skipped)\n", res.FileErrors)
	}
	printUnknownModels(os.Stderr, res.UnknownModels)
	return nil
}

// printUnknownModels warns about models that carry tokens but no price. Without
// this the records land in the store at $0 and the shortfall is invisible.
func printUnknownModels(w io.Writer, unknown map[string]int) {
	if len(unknown) == 0 {
		return
	}
	names := make([]string, 0, len(unknown))
	for m := range unknown {
		names = append(names, m)
	}
	sort.Strings(names)
	fmt.Fprintf(w, "\nwarning: %d model(s) are not in the pricing table — those records cost $0:\n", len(names))
	for _, m := range names {
		fmt.Fprintf(w, "  %-28s %d record(s)\n", m, unknown[m])
	}
	fmt.Fprintln(w, "Add them to core/pricing (Default) and rerun `claude-usage-lens reprice`.")
}

// --- reprice ---

func runReprice(args []string) error {
	fs := flag.NewFlagSet("reprice", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "report what would change without writing")
	cf := registerConfigFlags(fs, false)
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := cf.load()
	if err != nil {
		return err
	}

	st, dbPath, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()

	res, err := ingest.Reprice(st, pricingTable(cfg), *dryRun)
	if err != nil {
		return err
	}

	verb := "repriced"
	if *dryRun {
		verb = "would reprice"
	}
	fmt.Printf("%s → %s\n", verb, dbPath)
	fmt.Printf("  code records scanned: %d\n", res.Scanned)
	fmt.Printf("  records changed:      %d\n", res.Changed)
	fmt.Printf("  code cost:            $%.4f → $%.4f (Δ $%+.4f)\n",
		res.OldTotalUSD, res.NewTotalUSD, res.NewTotalUSD-res.OldTotalUSD)
	fmt.Println("\n(cowork records are not repriced — their cost comes from Anthropic's audit.jsonl)")
	printUnknownModels(os.Stderr, res.UnknownModels)
	return nil
}

// --- report ---

func runReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	since := fs.String("since", "", `start of range (2026-07-01 | 7d | today)`)
	until := fs.String("until", "", "end of range (inclusive date)")
	groupBy := fs.String("group-by", "day", "hour|day|week|month|session|project|model|entrypoint (comma-separated)")
	source := fs.String("source", "all", "code|cowork|all")
	entrypoint := fs.String("entrypoint", "", "filter by entrypoint (cli|claude-desktop|sdk-py|local-agent)")
	modelFilter := fs.String("model", "", "filter by model id (substring)")
	projectFilter := fs.String("project", "", "filter by project path (substring)")
	sortBy := fs.String("sort", "", "sort rows: key|cost|input|output|records|cache")
	top := fs.Int("top", 0, "keep only the top N rows after sorting (0 = all)")
	dense := fs.Bool("dense", false, "fill gaps in a time series with zero-cost buckets (single time group-by)")
	breakdown := fs.Bool("breakdown", false, "expand cache read/write columns")
	summary := fs.Bool("summary", false, "print period summary stats instead of rows")
	compare := fs.Bool("compare", false, "compare this period vs the preceding equal-length period (needs --since)")
	tz := fs.String("tz", "local", "timezone for day boundaries / today: local | utc | an IANA name (e.g. Asia/Tokyo)")
	asJSON := fs.Bool("json", false, "machine-readable JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}

	loc, err := resolveTZ(*tz)
	if err != nil {
		return err
	}
	sinceU, err := parseSince(*since, loc)
	if err != nil {
		return err
	}
	untilU, err := parseUntil(*until, loc)
	if err != nil {
		return err
	}
	src, err := sourceValue(*source)
	if err != nil {
		return err
	}

	st, _, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()

	load := func(sinceU, untilU int64) ([]model.PricedRecord, error) {
		recs, err := st.Query(store.Filter{Since: sinceU, Until: untilU, Source: src})
		if err != nil {
			return nil, err
		}
		return applyFilters(recs, *entrypoint, *modelFilter, *projectFilter), nil
	}

	recs, err := load(sinceU, untilU)
	if err != nil {
		return err
	}

	switch {
	case *compare:
		if sinceU == 0 {
			return fmt.Errorf("--compare requires --since")
		}
		until := untilU
		if until == 0 {
			until = time.Now().Unix()
		}
		prev, err := load(previousRange(sinceU, until))
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(buildComparison(recs, prev))
		}
		printComparison(os.Stdout, recs, prev)
		return nil

	case *summary:
		s := aggregate.Summarize(recs, loc)
		if *asJSON {
			return printJSON(s)
		}
		printSummary(os.Stdout, s)
		return nil
	}

	dims, err := aggregate.ParseDimensions(*groupBy)
	if err != nil {
		return err
	}
	rows, err := aggregate.Aggregate(recs, dims, loc)
	if err != nil {
		return err
	}
	if *dense {
		if len(dims) != 1 || !aggregate.IsTimeDimension(dims[0]) {
			return fmt.Errorf("--dense requires a single time group-by (hour|day|week|month)")
		}
		start := time.Unix(sinceU, 0).UTC()
		if sinceU == 0 {
			start = earliestTimestamp(recs)
		}
		end := time.Now().UTC()
		if untilU != 0 {
			end = time.Unix(untilU, 0).UTC()
		}
		if !start.IsZero() {
			rows = aggregate.DenseTimeRows(rows, dims[0], start, end, loc)
		}
	}
	if *sortBy != "" {
		if err := aggregate.SortRows(rows, *sortBy); err != nil {
			return err
		}
	}
	if *top > 0 && *top < len(rows) {
		rows = rows[:*top]
	}

	if *asJSON {
		return printJSON(rows)
	}
	printReport(os.Stdout, rows, *breakdown)
	return nil
}

// previousRange is the equally long range that ends where [since, until] begins.
// A query includes both ends, so the previous range stops one second earlier;
// sharing that second would count its records in both. It never reaches 0,
// which a query reads as "unbounded".
func previousRange(since, until int64) (int64, int64) {
	return max(since-(until-since)-1, 1), max(since-1, 1)
}

// earliestTimestamp returns the oldest non-zero record timestamp (UTC), or the
// zero time if none — used to bound --dense when no --since was given.
func earliestTimestamp(recs []model.PricedRecord) time.Time {
	var earliest time.Time
	for i := range recs {
		t := recs[i].Timestamp
		if t.IsZero() {
			continue
		}
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
		}
	}
	return earliest.UTC()
}

// applyFilters narrows records by entrypoint (exact), model (substring), and
// project (substring). Empty filters are no-ops.
func applyFilters(recs []model.PricedRecord, ep, mdl, project string) []model.PricedRecord {
	if ep == "" && mdl == "" && project == "" {
		return recs
	}
	out := make([]model.PricedRecord, 0, len(recs))
	for _, r := range recs {
		if ep != "" && string(r.Entrypoint) != ep {
			continue
		}
		if mdl != "" && !strings.Contains(r.Model, mdl) {
			continue
		}
		if project != "" && !strings.Contains(r.Project, project) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func printSummary(w io.Writer, s aggregate.Summary) {
	period := "(no dated records)"
	if s.FirstDay != "" {
		period = s.FirstDay + " → " + s.LastDay
	}
	fmt.Fprintf(w, "period:  %s  (%d active days)\n", period, s.ActiveDays)
	fmt.Fprintf(w, "records: %d    tokens: in %d / out %d / cache %d\n", s.Records, s.InputTokens, s.OutputTokens, s.CacheTokens)
	fmt.Fprintf(w, "total:   $%.2f    daily avg: $%.2f\n", s.TotalUSD, s.DailyAvgUSD)
	if s.PeakDay != "" {
		fmt.Fprintf(w, "peak:    %s $%.2f    projection(30d): $%.2f\n", s.PeakDay, s.PeakUSD, s.Projection30USD)
	}
	if s.UnpricedRecords > 0 {
		fmt.Fprintf(w, "unpriced: %d record(s) stored at $0 — %s\n", s.UnpricedRecords, formatUnpriced(s.UnpricedModels))
		fmt.Fprintln(w, "  (model absent from the rate table when ingested; update the table, then run `reprice`)")
	}
	fmt.Fprintln(w, "\nCosts are an API list-price EQUIVALENT (notional), not an actual bill.")
}

// formatUnpriced renders an unpriced-model breakdown as "model (n), model (n)",
// sorted by model id so the output is stable.
func formatUnpriced(models map[string]int) string {
	names := make([]string, 0, len(models))
	for m := range models {
		names = append(names, m)
	}
	sort.Strings(names)
	parts := make([]string, len(names))
	for i, m := range names {
		parts[i] = fmt.Sprintf("%s (%d)", m, models[m])
	}
	return strings.Join(parts, ", ")
}

// periodTotals is the cross-record sum used by --compare.
type periodTotals struct {
	Records      int     `json:"records"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CacheTokens  int64   `json:"cache_tokens"`
	CostUSD      float64 `json:"cost_usd"`
}

func totalsOf(recs []model.PricedRecord) periodTotals {
	var t periodTotals
	for _, r := range recs {
		t.Records++
		t.InputTokens += r.Usage.InputTokens
		t.OutputTokens += r.Usage.OutputTokens
		t.CacheTokens += r.Usage.CacheReadInputTokens + r.Usage.CacheCreation1h + r.Usage.CacheCreation5m
		t.CostUSD += r.Cost.ListPriceUSD
	}
	return t
}

type comparison struct {
	Current  periodTotals `json:"current"`
	Previous periodTotals `json:"previous"`
}

func buildComparison(cur, prev []model.PricedRecord) comparison {
	return comparison{Current: totalsOf(cur), Previous: totalsOf(prev)}
}

func printComparison(w io.Writer, cur, prev []model.PricedRecord) {
	c, p := totalsOf(cur), totalsOf(prev)
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "METRIC\tCURRENT\tPREVIOUS\tDELTA\tDELTA%")
	row := func(name string, cur, prev float64, money bool) {
		d := cur - prev
		pct := "—"
		if prev != 0 {
			pct = fmt.Sprintf("%+.1f%%", d/prev*100)
		}
		if money {
			fmt.Fprintf(tw, "%s\t$%.2f\t$%.2f\t%+.2f\t%s\n", name, cur, prev, d, pct)
		} else {
			fmt.Fprintf(tw, "%s\t%.0f\t%.0f\t%+.0f\t%s\n", name, cur, prev, d, pct)
		}
	}
	row("cost(USD)", c.CostUSD, p.CostUSD, true)
	row("input", float64(c.InputTokens), float64(p.InputTokens), false)
	row("output", float64(c.OutputTokens), float64(p.OutputTokens), false)
	row("records", float64(c.Records), float64(p.Records), false)
	tw.Flush()
	fmt.Fprintln(w, "\ncurrent vs. the preceding equal-length period. Costs are notional.")
}

func printReport(w io.Writer, rows []aggregate.Row, breakdown bool) {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	var trec int
	var tin, tout, tread, twrite int64
	var tcost float64

	if breakdown {
		fmt.Fprintln(tw, "KEY\tRECORDS\tINPUT\tOUTPUT\tCACHE-RD\tCACHE-WR\tCOST(USD)")
	} else {
		fmt.Fprintln(tw, "KEY\tRECORDS\tINPUT\tOUTPUT\tCACHE\tCOST(USD)")
	}
	for _, r := range rows {
		trec += r.Records
		tin += r.InputTokens
		tout += r.OutputTokens
		tread += r.CacheReadTokens
		twrite += r.CacheWriteTokens
		tcost += r.CostUSD
		if breakdown {
			fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\t$%.4f\n", r.Key, r.Records, r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWriteTokens, r.CostUSD)
		} else {
			fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t$%.4f\n", r.Key, r.Records, r.InputTokens, r.OutputTokens, r.CacheTokens, r.CostUSD)
		}
	}
	if breakdown {
		fmt.Fprintf(tw, "TOTAL\t%d\t%d\t%d\t%d\t%d\t$%.4f\n", trec, tin, tout, tread, twrite, tcost)
	} else {
		fmt.Fprintf(tw, "TOTAL\t%d\t%d\t%d\t%d\t$%.4f\n", trec, tin, tout, tread+twrite, tcost)
	}
	tw.Flush()
	fmt.Fprintln(w, "\nCosts are an API list-price EQUIVALENT (notional), not an actual bill.")
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// --- sessions ---

func runSessions(args []string) error {
	fs := flag.NewFlagSet("sessions", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "machine-readable JSON output")
	if err := fs.Parse(args); err != nil {
		return err
	}
	st, _, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()

	recs, err := st.Query(store.Filter{})
	if err != nil {
		return err
	}
	// Session grouping isn't time-based, so the timezone is irrelevant here.
	rows, err := aggregate.Aggregate(recs, []aggregate.Dimension{aggregate.BySession}, time.Local)
	if err != nil {
		return err
	}
	if *asJSON {
		return printJSON(rows)
	}
	printReport(os.Stdout, rows, false)
	return nil
}

// --- models ---

func runModels(args []string) error {
	fs := flag.NewFlagSet("models", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "machine-readable JSON output")
	cf := registerConfigFlags(fs, false)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := cf.load()
	if err != nil {
		return err
	}
	tbl := pricingTable(cfg)
	overridden := map[string]bool{}
	for _, m := range cfg.OverriddenModels() {
		overridden[m] = true
	}
	if *asJSON {
		return printJSON(tbl)
	}
	names := make([]string, 0, len(tbl))
	for k := range tbl {
		names = append(names, k)
	}
	sort.Strings(names)

	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "MODEL\tINPUT/Mtok\tOUTPUT/Mtok\tFAST-IN\tFAST-OUT\tLONG-CONTEXT\tCACHE-READ\tWRITE-5m\tWRITE-1h\tSOURCE")
	for _, m := range names {
		r := tbl[m]
		src := "built-in"
		if overridden[m] {
			src = "config"
		}
		fastIn, fastOut := "—", "—"
		if r.HasFast() {
			fastIn = fmt.Sprintf("$%.2f", r.FastInputPerMTok)
			fastOut = fmt.Sprintf("$%.2f", r.FastOutputPerMTok)
		}
		fmt.Fprintf(tw, "%s\t$%.2f\t$%.2f\t%s\t%s\t%s\t%gx\t%gx\t%gx\t%s\n", m, r.InputPerMTok, r.OutputPerMTok,
			fastIn, fastOut, longContextLabel(r), r.CacheReadMultiplier, r.CacheWrite5mMultiplier, r.CacheWrite1hMultiplier, src)
	}
	tw.Flush()
	fmt.Printf("\nRates USD per 1M tokens (built-in table as of %s).\n", pricing.VerifiedOn)
	fmt.Println("FAST-* is the `speed: \"fast\"` premium tier; \"—\" means the model has no fast mode.")
	fmt.Println("LONG-CONTEXT is the input/output pair for a prompt over the threshold (input + cache tokens); \"—\" means flat pricing.")
	fmt.Println("Override via config.toml [pricing.models], then run `reprice` to apply to stored history.")
	return nil
}

// longContextLabel renders a model's long-context tier for the models table,
// e.g. ">100k $0.50/$2.50", or "—" when the model is priced flat.
func longContextLabel(r pricing.Rates) string {
	if !r.HasLongContext() {
		return "—"
	}
	th := strconv.FormatInt(r.LongContextThreshold, 10)
	if r.LongContextThreshold%1000 == 0 {
		th = strconv.FormatInt(r.LongContextThreshold/1000, 10) + "k"
	}
	return fmt.Sprintf(">%s $%.2f/$%.2f", th, r.LongInputPerMTok, r.LongOutputPerMTok)
}

// --- verify (cross-check our cost against Cowork audit.jsonl ground truth) ---

func runVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	asJSON := fs.Bool("json", false, "machine-readable JSON output")
	cf := registerConfigFlags(fs, true)
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := cf.load()
	if err != nil {
		return err
	}
	roots, err := cf.roots(cfg)
	if err != nil {
		return err
	}
	auditFiles, err := audit.DiscoverFiles(roots.CoworkRoot)
	if err != nil {
		return err
	}
	if len(auditFiles) == 0 {
		return fmt.Errorf("no Cowork audit.jsonl found under %s (verify needs Cowork data)", roots.CoworkRoot)
	}

	tbl := pricingTable(cfg)
	host, _ := os.Hostname()

	type vrow struct {
		Session  string  `json:"session"`
		OursUSD  float64 `json:"ours_usd"`
		TruthUSD float64 `json:"truth_usd"`
		DeltaUSD float64 `json:"delta_usd"`
	}
	var rows []vrow
	var sumOurs, sumTruth float64

	for _, af := range auditFiles {
		dir := filepath.Dir(af)
		g, err := audit.Parse(af)
		if err != nil {
			continue
		}
		// Our cost for every transcript under the same session dir (incl subagents).
		files, _ := collect.Discover("", dir)
		var recs []model.UsageRecord
		for _, fl := range files {
			rs, err := collect.ParseFile(fl.Path, model.SourceCowork, host)
			if err != nil {
				continue
			}
			recs = append(recs, rs...)
		}
		recs = collect.Dedup(recs)
		var ours float64
		for _, r := range recs {
			ours += cost.ComputeRecord(r, tbl).ListPriceUSD
		}
		rows = append(rows, vrow{filepath.Base(dir), ours, g.TotalUSD, ours - g.TotalUSD})
		sumOurs += ours
		sumTruth += g.TotalUSD
	}

	if *asJSON {
		return printJSON(map[string]any{
			"sessions":        rows,
			"total_ours_usd":  sumOurs,
			"total_truth_usd": sumTruth,
			"total_delta_usd": sumOurs - sumTruth,
		})
	}

	pctOf := func(delta, truth float64) string {
		if truth == 0 {
			return "—"
		}
		return fmt.Sprintf("%+.1f%%", delta/truth*100)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "SESSION\tOURS(USD)\tAUDIT(USD)\tDELTA\tDELTA%")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t$%.4f\t$%.4f\t%+.4f\t%s\n", r.Session, r.OursUSD, r.TruthUSD, r.DeltaUSD, pctOf(r.DeltaUSD, r.TruthUSD))
	}
	fmt.Fprintf(tw, "TOTAL\t$%.4f\t$%.4f\t%+.4f\t%s\n", sumOurs, sumTruth, sumOurs-sumTruth, pctOf(sumOurs-sumTruth, sumTruth))
	tw.Flush()
	fmt.Println("\nOURS = cost recomputed from transcripts (the model the `code` source uses);")
	fmt.Println("AUDIT = Cowork audit.jsonl total_cost_usd (ground truth). Deltas come from the")
	fmt.Println("transcript omitting internal helper calls and including replayed turns — not from")
	fmt.Println("the pricing (exact when tokens match). Stored cowork cost is taken from audit directly.")
	return nil
}

// --- watch (near-real-time: poll + incremental ingest) ---

func runWatch(args []string) error {
	fs := flag.NewFlagSet("watch", flag.ExitOnError)
	intervalStr := fs.String("interval", "5s", "poll interval (e.g. 5s, 30s, 2m)")
	source := fs.String("source", "all", "code|cowork|all")
	cf := registerConfigFlags(fs, true)
	if err := fs.Parse(args); err != nil {
		return err
	}
	interval, err := time.ParseDuration(*intervalStr)
	if err != nil || interval < time.Second {
		return fmt.Errorf("bad --interval %q (min 1s)", *intervalStr)
	}

	var sources map[model.Source]bool
	if sv, err := sourceValue(*source); err != nil {
		return err
	} else if sv != "" {
		sources = map[model.Source]bool{sv: true}
	}

	cfg, err := cf.load()
	if err != nil {
		return err
	}
	roots, err := cf.roots(cfg)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	st, dbPath, err := openStore()
	if err != nil {
		return err
	}
	defer st.Close()
	tbl := pricingTable(cfg)

	// tick runs one incremental ingest and returns new-record count + current
	// grand totals (records, cost).
	tick := func() (newRecs, count int, total float64, err error) {
		res, err := ingest.Run(st, roots, tbl, host, sources)
		if err != nil {
			return 0, 0, 0, err
		}
		recs, err := st.Query(store.Filter{})
		if err != nil {
			return 0, 0, 0, err
		}
		for _, r := range recs {
			total += r.Cost.ListPriceUSD
		}
		return res.NewRecords, len(recs), total, nil
	}

	stamp := func() string { return time.Now().Format("15:04:05") }

	fmt.Printf("watching (interval %s, Ctrl-C to stop) → %s\n", interval, dbPath)
	_, count, total, err := tick()
	if err != nil {
		return err
	}
	fmt.Printf("[%s] baseline: %d records, total $%.2f\n", stamp(), count, total)
	prevTotal := total

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			fmt.Println("\nstopped.")
			return nil
		case <-ticker.C:
			n, count, total, err := tick()
			if err != nil {
				fmt.Fprintf(os.Stderr, "ingest error: %v\n", err)
				continue
			}
			if n > 0 {
				fmt.Printf("[%s] +%d rec (Δ$%.2f)   now: %d rec / $%.2f\n", stamp(), n, total-prevTotal, count, total)
				prevTotal = total
			}
		}
	}
}

// --- daemon (register periodic ingest with the OS scheduler) ---

func runDaemon(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: claude-usage-lens daemon <install|uninstall|status> [flags]")
	}
	action, rest := args[0], args[1:]
	switch action {
	case "install":
		fs := flag.NewFlagSet("daemon install", flag.ExitOnError)
		intervalStr := fs.String("interval", "15m", "how often to ingest (e.g. 15m, 1h)")
		dryRun := fs.Bool("dry-run", false, "print the service config without installing")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		interval, err := time.ParseDuration(*intervalStr)
		if err != nil || interval < time.Minute {
			return fmt.Errorf("bad --interval %q (min 1m)", *intervalStr)
		}
		bin, err := os.Executable()
		if err != nil {
			return err
		}
		if *dryRun {
			cfg, err := platform.RenderDaemonConfig(bin, int(interval.Seconds()))
			if err != nil {
				return err
			}
			fmt.Print(cfg)
			return nil
		}
		info, err := platform.InstallDaemon(bin, int(interval.Seconds()))
		if err != nil {
			return err
		}
		fmt.Printf("installed %s daemon '%s' — runs `ingest` every %s\n  config: %s\n", info.Kind, info.Label, interval, info.ConfigPath)
		return nil

	case "uninstall":
		info, err := platform.UninstallDaemon()
		if err != nil {
			return err
		}
		fmt.Printf("removed daemon '%s'\n  (%s)\n", info.Label, info.ConfigPath)
		return nil

	case "status":
		info, err := platform.DaemonStatus()
		if err != nil {
			return err
		}
		state := "not installed"
		if info.Loaded {
			state = "loaded (running periodically)"
		} else if fileExists(info.ConfigPath) {
			state = "installed but not loaded"
		}
		fmt.Printf("daemon '%s' (%s): %s\n  config: %s\n", info.Label, info.Kind, state, info.ConfigPath)
		return nil

	default:
		return fmt.Errorf("unknown daemon action %q (want install|uninstall|status)", action)
	}
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// --- doctor (diagnoses resolved paths) ---

func runDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	cf := registerConfigFlags(fs, true)
	if err := fs.Parse(args); err != nil {
		return err
	}

	// Report the config before anything else: if it fails to parse, that is the
	// finding, and every path below would be the un-overridden default anyway.
	cfg, cfgPath, cfgFound, cfgErr := config.Load(*cf.path)
	defaults, err := platform.SourceRoots()
	if err != nil {
		return err
	}
	roots, err := cf.roots(cfg)
	if err != nil {
		return err
	}
	data, _ := platform.DataDir()

	fmt.Printf("claude-usage-lens doctor (%s/%s)\n\n", runtime.GOOS, runtime.GOARCH)

	fmt.Printf("config: %s\n", cfgPath)
	switch {
	case cfgErr != nil:
		fmt.Printf("  [INVALID] %v\n", cfgErr)
	case !cfgFound:
		fmt.Println("  [absent ] using built-in defaults (every setting is optional)")
	default:
		fmt.Println("  [loaded ]")
		if models := cfg.OverriddenModels(); len(models) > 0 {
			fmt.Printf("  price overrides: %s\n", strings.Join(models, ", "))
		}
	}

	fmt.Println("\nsources:")
	reportDir("code", roots.CodeRoot, defaults.CodeRoot)
	reportDir("cowork", roots.CoworkRoot, defaults.CoworkRoot)
	fmt.Printf("\ndata:   %s\n", data)
	fmt.Println("\n(source paths are overridable via config [sources] and --code-root / --cowork-root)")

	// A broken config is a failure, not a note — exit non-zero so a scripted
	// health check catches it.
	return cfgErr
}

// reportDir prints the effective directory and, when it differs from the
// OS-inferred default, says so — otherwise an override that silently failed to
// apply is indistinguishable from one that worked.
func reportDir(label, dir, osDefault string) {
	status := "MISSING"
	entries := 0
	if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
		status = "ok"
		if matches, err := filepath.Glob(filepath.Join(dir, "*")); err == nil {
			entries = len(matches)
		}
	}
	fmt.Printf("  %-7s [%-7s] %s\n", label, status, dir)
	if dir != osDefault {
		fmt.Printf("           overridden (OS default: %s)\n", osDefault)
	}
	if status == "ok" {
		fmt.Printf("           %d top-level entr%s\n", entries, plural(entries))
	}
}

func plural(n int) string {
	if n == 1 {
		return "y"
	}
	return "ies"
}
