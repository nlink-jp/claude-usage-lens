package cost

import (
	"math"
	"testing"

	"github.com/nlink-jp/claude-usage-lens/core/model"
	"github.com/nlink-jp/claude-usage-lens/core/pricing"
)

func almostEqual(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// synthetic rates — NOT real Claude prices, chosen for clean arithmetic:
// $3/Mtok input, $15/Mtok output, cache read 0.1×, 1h 2×, 5m 1.25×, web search $0.01/req.
var testRates = pricing.Rates{
	InputPerMTok:           3.0,
	OutputPerMTok:          15.0,
	CacheReadMultiplier:    0.1,
	CacheWrite1hMultiplier: 2.0,
	CacheWrite5mMultiplier: 1.25,
	WebSearchPerReq:        0.01,
	WebFetchPerReq:         0.0,
}

func TestCompute(t *testing.T) {
	tests := []struct {
		name string
		u    model.Usage
		tier string
		want float64
	}{
		{
			name: "input and output",
			u:    model.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000},
			tier: "standard",
			want: 3.0 + 15.0,
		},
		{
			name: "cache read is 0.1x input",
			u:    model.Usage{CacheReadInputTokens: 1_000_000},
			tier: "standard",
			want: 0.3,
		},
		{
			name: "cache writes 1h=2x and 5m=1.25x",
			u:    model.Usage{CacheCreation1h: 1_000_000, CacheCreation5m: 1_000_000},
			tier: "standard",
			want: 6.0 + 3.75,
		},
		{
			name: "web search billed per request",
			u:    model.Usage{WebSearchRequests: 5},
			tier: "standard",
			want: 0.05,
		},
		{
			name: "batch tier halves the total",
			u:    model.Usage{InputTokens: 1_000_000},
			tier: "batch",
			want: 1.5,
		},
		{
			name: "empty usage costs nothing",
			u:    model.Usage{},
			tier: "standard",
			want: 0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Compute(tc.u, testRates, tc.tier, "standard")
			if !almostEqual(got, tc.want) {
				t.Errorf("Compute() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestComputeRecord_KnownModel(t *testing.T) {
	tbl := pricing.Table{"test-model": testRates}
	rec := model.UsageRecord{
		Model:       "test-model",
		ServiceTier: "standard",
		Usage:       model.Usage{InputTokens: 1_000_000},
	}
	if c := ComputeRecord(rec, tbl); !almostEqual(c.ListPriceUSD, 3.0) {
		t.Errorf("ComputeRecord() = %v, want 3.0", c.ListPriceUSD)
	}
}

func TestComputeRecord_SyntheticModelIsFree(t *testing.T) {
	tbl := pricing.Table{"test-model": testRates}
	rec := model.UsageRecord{Model: "<synthetic>", Usage: model.Usage{InputTokens: 999_999}}
	if c := ComputeRecord(rec, tbl); c.ListPriceUSD != 0 {
		t.Errorf("synthetic model cost = %v, want 0", c.ListPriceUSD)
	}
}

// fastRates adds a fast tier to testRates: $6/Mtok in, $30/Mtok out — double the
// standard pair, matching the real Opus 5 relationship ($5/$25 → $10/$50).
var fastRates = func() pricing.Rates {
	r := testRates
	r.FastInputPerMTok = 6.0
	r.FastOutputPerMTok = 30.0
	return r
}()

func TestCompute_FastModeUsesThePremiumPair(t *testing.T) {
	u := model.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}

	if got := Compute(u, fastRates, "standard", pricing.SpeedStandard); !almostEqual(got, 18.0) {
		t.Errorf("standard speed = %v, want 18.0 (3 + 15)", got)
	}
	if got := Compute(u, fastRates, "standard", pricing.SpeedFast); !almostEqual(got, 36.0) {
		t.Errorf("fast speed = %v, want 36.0 (6 + 30)", got)
	}
}

// Cache multipliers are relative to the *effective* input price, so a fast-mode
// cache read costs 0.1x the fast rate — not 0.1x the standard one.
func TestCompute_FastModeScalesCacheToo(t *testing.T) {
	u := model.Usage{CacheReadInputTokens: 1_000_000, CacheCreation1h: 1_000_000}

	// standard: 1M×3×0.1 + 1M×3×2 = 0.3 + 6 = 6.3
	if got := Compute(u, fastRates, "standard", pricing.SpeedStandard); !almostEqual(got, 6.3) {
		t.Errorf("standard cache = %v, want 6.3", got)
	}
	// fast: 1M×6×0.1 + 1M×6×2 = 0.6 + 12 = 12.6
	if got := Compute(u, fastRates, "standard", pricing.SpeedFast); !almostEqual(got, 12.6) {
		t.Errorf("fast cache = %v, want 12.6", got)
	}
}

// A fast-flagged record on a model with no fast tier bills at standard rates —
// the same thing the API does when a model ignores the fast request.
func TestCompute_FastOnModelWithoutFastTierFallsBack(t *testing.T) {
	u := model.Usage{InputTokens: 1_000_000}
	if got := Compute(u, testRates, "standard", pricing.SpeedFast); !almostEqual(got, 3.0) {
		t.Errorf("fast on a standard-only model = %v, want the standard 3.0", got)
	}
}

// An empty speed means "transcript predates the field", i.e. standard.
func TestCompute_UnknownSpeedIsStandard(t *testing.T) {
	u := model.Usage{InputTokens: 1_000_000}
	for _, speed := range []string{"", "turbo"} {
		if got := Compute(u, fastRates, "standard", speed); !almostEqual(got, 3.0) {
			t.Errorf("speed %q = %v, want the standard 3.0", speed, got)
		}
	}
}

func TestComputeRecord_CarriesSpeedThrough(t *testing.T) {
	tbl := pricing.Table{"test-model": fastRates}
	rec := model.UsageRecord{
		Model:       "test-model",
		ServiceTier: "standard",
		Speed:       pricing.SpeedFast,
		Usage:       model.Usage{InputTokens: 1_000_000},
	}
	if c := ComputeRecord(rec, tbl); !almostEqual(c.ListPriceUSD, 6.0) {
		t.Errorf("ComputeRecord() = %v, want 6.0 (fast rate)", c.ListPriceUSD)
	}
}

// Claude Fable 5.1 prices cache reads at $0.25/MTok (0.025× its $10 input),
// against $1.00/MTok on Fable 5. This is the one per-model multiplier in the
// built-in table, and the engine must take it from the record's own entry —
// a shared 0.1× constant would quadruple every Fable 5.1 cache read.
func TestComputeRecord_Fable51CacheRead(t *testing.T) {
	tbl := pricing.Default()
	read := model.Usage{CacheReadInputTokens: 1_000_000}
	cases := []struct {
		model string
		want  float64
	}{
		{"claude-fable-5-1", 0.25},
		{"claude-fable-5-1[1m]", 0.25},
		{"claude-mythos-5-1", 0.25},
		{"claude-fable-5", 1.00},
	}
	for _, c := range cases {
		rec := model.UsageRecord{Model: c.model, ServiceTier: "standard", Usage: read}
		if got := ComputeRecord(rec, tbl).ListPriceUSD; !almostEqual(got, c.want) {
			t.Errorf("%s: 1M cache-read tokens = $%v, want $%v", c.model, got, c.want)
		}
	}
	// Everything else on Fable 5.1 is priced as on Fable 5.
	rest := model.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000, CacheCreation1h: 1_000_000, CacheCreation5m: 1_000_000}
	f51 := ComputeRecord(model.UsageRecord{Model: "claude-fable-5-1", ServiceTier: "standard", Usage: rest}, tbl).ListPriceUSD
	f5 := ComputeRecord(model.UsageRecord{Model: "claude-fable-5", ServiceTier: "standard", Usage: rest}, tbl).ListPriceUSD
	if !almostEqual(f51, f5) || !almostEqual(f51, 10+50+20+12.5) {
		t.Errorf("non-cache-read usage: fable-5-1 = $%v, fable-5 = $%v, want both $92.50", f51, f5)
	}
}

// Claude Fable 5.2 / Mythos 5.2 reproduce their pricing-page row column by
// column: $8 input, $10 / $16 cache writes, $0.20 cache read (0.025× of $8,
// the Fable 5.1 footnote on a lower base), $40 output — and the first fast
// tier on a Fable or Mythos, $16/$80, with the 0.025× on top of the fast input.
func TestComputeRecord_Fable52(t *testing.T) {
	tbl := pricing.Default()
	cases := []struct {
		name  string
		speed string
		usage model.Usage
		want  float64
	}{
		{"input", "", model.Usage{InputTokens: 1_000_000}, 8},
		{"5m cache write", "", model.Usage{CacheCreation5m: 1_000_000}, 10},
		{"1h cache write", "", model.Usage{CacheCreation1h: 1_000_000}, 16},
		{"cache read", "", model.Usage{CacheReadInputTokens: 1_000_000}, 0.20},
		{"output", "", model.Usage{OutputTokens: 1_000_000}, 40},
		{"fast in/out", pricing.SpeedFast, model.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}, 16 + 80},
		{"fast cache read", pricing.SpeedFast, model.Usage{CacheReadInputTokens: 1_000_000}, 0.40},
	}
	for _, c := range cases {
		for _, m := range []string{"claude-fable-5-2", "claude-fable-5-2[1m]", "claude-mythos-5-2"} {
			rec := model.UsageRecord{Model: m, ServiceTier: "standard", Speed: c.speed, Usage: c.usage}
			if got := ComputeRecord(rec, tbl).ListPriceUSD; !almostEqual(got, c.want) {
				t.Errorf("%s %s: $%v, want $%v", m, c.name, got, c.want)
			}
		}
	}
}

// Claude Opus 5.5 is the second per-model cache-read exception: $0.20/MTok,
// 0.05× its $4 input (a shared 0.1× would double it). Its fast tier is $8/$40,
// not Opus 5's $10/$50, and the 0.05× applies on top of the fast input price.
func TestComputeRecord_Opus55(t *testing.T) {
	tbl := pricing.Default()
	cases := []struct {
		name  string
		speed string
		usage model.Usage
		want  float64
	}{
		{"cache read", "", model.Usage{CacheReadInputTokens: 1_000_000}, 0.20},
		{"standard in/out/writes", "", model.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000, CacheCreation1h: 1_000_000, CacheCreation5m: 1_000_000}, 4 + 20 + 8 + 5},
		{"fast in/out", pricing.SpeedFast, model.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}, 8 + 40},
		{"fast cache read", pricing.SpeedFast, model.Usage{CacheReadInputTokens: 1_000_000}, 0.40},
	}
	for _, c := range cases {
		for _, m := range []string{"claude-opus-5-5", "claude-opus-5-5[1m]"} {
			rec := model.UsageRecord{Model: m, ServiceTier: "standard", Speed: c.speed, Usage: c.usage}
			if got := ComputeRecord(rec, tbl).ListPriceUSD; !almostEqual(got, c.want) {
				t.Errorf("%s %s: $%v, want $%v", m, c.name, got, c.want)
			}
		}
	}
}

// Claude Opus 5.6 and Claude Sonnet 5.6 reproduce their pricing-page rows
// column by column, in the page's own dollar cells: $4 / $5 / $8 / $0.20 / $20
// and $2 / $2.50 / $4 / $0.10 / $10. Opus 5.6 has the $8/$40 fast pair with the
// 0.05× read on top; Sonnet 5.6 has none and bills a fast flag as standard.
func TestComputeRecord_OpusSonnet56(t *testing.T) {
	tbl := pricing.Default()
	const m = 1_000_000
	inOut := model.Usage{InputTokens: m, OutputTokens: m}
	cases := []struct {
		name         string
		speed        string
		usage        model.Usage
		opus, sonnet float64
	}{
		{"input", "", model.Usage{InputTokens: m}, 4, 2},
		{"5m cache write", "", model.Usage{CacheCreation5m: m}, 5, 2.50},
		{"1h cache write", "", model.Usage{CacheCreation1h: m}, 8, 4},
		{"cache read", "", model.Usage{CacheReadInputTokens: m}, 0.20, 0.10},
		{"output", "", model.Usage{OutputTokens: m}, 20, 10},
		{"fast in/out", pricing.SpeedFast, inOut, 8 + 40, 2 + 10},
		{"fast cache read", pricing.SpeedFast, model.Usage{CacheReadInputTokens: m}, 0.40, 0.10},
	}
	for _, c := range cases {
		for id, want := range map[string]float64{
			"claude-opus-5-6": c.opus, "claude-opus-5-6[1m]": c.opus,
			"claude-sonnet-5-6": c.sonnet, "claude-sonnet-5-6[1m]": c.sonnet,
		} {
			rec := model.UsageRecord{Model: id, ServiceTier: "standard", Speed: c.speed, Usage: c.usage}
			if got := ComputeRecord(rec, tbl).ListPriceUSD; !almostEqual(got, want) {
				t.Errorf("%s %s: $%v, want $%v", id, c.name, got, want)
			}
		}
	}
}

// Claude Sonnet 5.5 reproduces its pricing-page row column by column: $2 input,
// $2.50 / $4 cache writes, $0.10 cache read, $10 output. The read is 0.05× of
// $2 — footnoted with Opus 5.5 — not Sonnet 5's standard 0.1× ($0.20). It has
// no fast tier: a fast-flagged record bills at standard rates.
func TestComputeRecord_Sonnet55(t *testing.T) {
	tbl := pricing.Default()
	cases := []struct {
		name  string
		speed string
		usage model.Usage
		want  float64
	}{
		{"input", "", model.Usage{InputTokens: 1_000_000}, 2},
		{"5m cache write", "", model.Usage{CacheCreation5m: 1_000_000}, 2.50},
		{"1h cache write", "", model.Usage{CacheCreation1h: 1_000_000}, 4},
		{"cache read", "", model.Usage{CacheReadInputTokens: 1_000_000}, 0.10},
		{"output", "", model.Usage{OutputTokens: 1_000_000}, 10},
		{"fast falls back to standard", pricing.SpeedFast, model.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}, 2 + 10},
	}
	for _, c := range cases {
		for _, m := range []string{"claude-sonnet-5-5", "claude-sonnet-5-5[1m]"} {
			rec := model.UsageRecord{Model: m, ServiceTier: "standard", Speed: c.speed, Usage: c.usage}
			if got := ComputeRecord(rec, tbl).ListPriceUSD; !almostEqual(got, c.want) {
				t.Errorf("%s %s: $%v, want $%v", m, c.name, got, c.want)
			}
		}
	}
}

// Claude Haiku 5.5 reproduces both of its pricing-page rows. Each case keeps
// its prompt on one side of the 100,000-token threshold, and the expected
// dollar amounts are the page's own cells: $0.10 / $0.125 / $0.20 / $0.01 /
// $0.50 under it, $0.50 / $0.625 / $1 / $0.05 / $2.50 over it.
func TestComputeRecord_Haiku55(t *testing.T) {
	tbl := pricing.Default()
	cases := []struct {
		name  string
		usage model.Usage
		want  float64
	}{
		// Under the threshold: 100k tokens of one kind, priced per MTok ÷ 10.
		{"input, short", model.Usage{InputTokens: 100_000}, 0.10 / 10},
		{"5m write, short", model.Usage{CacheCreation5m: 100_000}, 0.125 / 10},
		{"1h write, short", model.Usage{CacheCreation1h: 100_000}, 0.20 / 10},
		{"cache read, short", model.Usage{CacheReadInputTokens: 100_000}, 0.01 / 10},
		{"output, short", model.Usage{InputTokens: 1, OutputTokens: 1_000_000}, 0.10/1e6 + 0.50},
		// Over the threshold: 1M tokens of one kind.
		{"input, long", model.Usage{InputTokens: 1_000_000}, 0.50},
		{"5m write, long", model.Usage{CacheCreation5m: 1_000_000}, 0.625},
		{"1h write, long", model.Usage{CacheCreation1h: 1_000_000}, 1},
		{"cache read, long", model.Usage{CacheReadInputTokens: 1_000_000}, 0.05},
		{"output, long", model.Usage{InputTokens: 100_001, OutputTokens: 1_000_000}, 100_001*0.50/1e6 + 2.50},
		// The prompt counts cache reads and writes: 2 uncached input tokens on
		// top of 120k cache reads is a long prompt, and the whole request —
		// output included — moves to the higher pair.
		{"cache tokens push the prompt over", model.Usage{InputTokens: 2, CacheReadInputTokens: 120_000, OutputTokens: 1_000},
			2*0.50/1e6 + 120_000*0.05/1e6 + 1_000*2.50/1e6},
		// Output tokens are not part of the prompt.
		{"output does not count toward the prompt", model.Usage{InputTokens: 50_000, OutputTokens: 100_000},
			50_000*0.10/1e6 + 100_000*0.50/1e6},
	}
	for _, c := range cases {
		for _, m := range []string{"claude-haiku-5-5", "claude-haiku-5-5[1m]"} {
			rec := model.UsageRecord{Model: m, ServiceTier: "standard", Usage: c.usage}
			if got := ComputeRecord(rec, tbl).ListPriceUSD; !almostEqual(got, c.want) {
				t.Errorf("%s %s: $%v, want $%v", m, c.name, got, c.want)
			}
		}
	}
}

// Batch halves a long-context request like any other.
func TestComputeRecord_Haiku55LongBatch(t *testing.T) {
	rec := model.UsageRecord{Model: "claude-haiku-5-5", ServiceTier: "batch", Usage: model.Usage{InputTokens: 1_000_000}}
	if got := ComputeRecord(rec, pricing.Default()).ListPriceUSD; !almostEqual(got, 0.25) {
		t.Errorf("batch long input = $%v, want $0.25", got)
	}
}
