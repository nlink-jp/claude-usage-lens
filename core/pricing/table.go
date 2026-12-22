// Package pricing holds per-model rate tables and token-type multipliers.
// It is self-contained (no I/O, no other core deps) so the cost engine stays pure.
package pricing

import "strings"

// Rates are USD prices per 1,000,000 tokens for a single model, plus the
// cache/token-type multipliers applied relative to the input price.
type Rates struct {
	InputPerMTok           float64 // base input, USD / 1M tok
	OutputPerMTok          float64 // base output, USD / 1M tok
	CacheReadMultiplier    float64 // × the effective input price (typically 0.1)
	CacheWrite1hMultiplier float64 // × the effective input price (typically 2.0)
	CacheWrite5mMultiplier float64 // × the effective input price (typically 1.25)
	WebSearchPerReq        float64 // USD per server web_search request
	WebFetchPerReq         float64 // USD per server web_fetch request

	// Fast-mode prices (`speed: "fast"`). Zero means the model has no fast tier,
	// in which case a fast-flagged record is billed at the standard rates — which
	// is also what the API does on a model that silently ignores the request.
	FastInputPerMTok  float64
	FastOutputPerMTok float64

	// Long-context prices. A request whose prompt is longer than
	// LongContextThreshold tokens pays this pair instead of the base one, and
	// the cache multipliers apply on top of it. A zero threshold means the
	// model is priced flat across its whole context window (every model except
	// Claude Haiku 5.5).
	LongContextThreshold int64
	LongInputPerMTok     float64
	LongOutputPerMTok    float64
}

// Speed selects which price pair applies to a record.
const (
	SpeedStandard = "standard"
	SpeedFast     = "fast"
)

// Base returns the input/output prices in effect for a request of the given
// speed whose prompt is promptTokens long. Fast mode and the long-context tier
// are both premiums on the same model, so the cache multipliers apply on top of
// whichever pair this returns — a cache read during a fast-mode turn costs
// the model's read multiplier × the *fast* input price, not the standard one.
//
// An unrecognised speed, or fast on a model with no fast tier, falls back to
// the standard pair: over-charging usage we cannot confirm would be worse than
// reporting it at the rate the API would have billed.
//
// Fast wins over the long-context tier: the pricing page states fast-mode
// pricing applies across the full context window. No model has both today.
func (r Rates) Base(speed string, promptTokens int64) (input, output float64) {
	if speed == SpeedFast && r.HasFast() {
		return r.FastInputPerMTok, r.FastOutputPerMTok
	}
	if r.HasLongContext() && promptTokens > r.LongContextThreshold {
		return r.LongInputPerMTok, r.LongOutputPerMTok
	}
	return r.InputPerMTok, r.OutputPerMTok
}

// HasFast reports whether the model has a fast-mode price tier.
func (r Rates) HasFast() bool {
	return r.FastInputPerMTok > 0 || r.FastOutputPerMTok > 0
}

// HasLongContext reports whether the model has a long-context price tier. A
// threshold without prices is not a tier: billing those requests at $0 would
// be the silent undercount this table exists to prevent.
func (r Rates) HasLongContext() bool {
	return r.LongContextThreshold > 0 && (r.LongInputPerMTok > 0 || r.LongOutputPerMTok > 0)
}

// TierMultiplier scales the whole cost by service tier.
func TierMultiplier(tier string) float64 {
	switch tier {
	case "batch":
		return 0.5
	default: // standard, priority
		return 1.0
	}
}

// Table maps a model name to its Rates. The built-in Default is overridden by
// the user's config.toml [pricing] section at load time.
type Table map[string]Rates

// Standard cache multipliers, relative to the base input rate: a cache read
// costs 0.1×, a 5-minute ephemeral cache write 1.25×, and a 1-hour ephemeral
// cache write 2×. The write multipliers hold for every model. The read
// multiplier has footnoted exceptions on Anthropic's pricing page: Claude
// Fable 5.2 / 5.1 and Claude Mythos 5.2 / 5.1 charge cache reads at 0.025×
// ($0.20/MTok against 5.2's $8 base, $0.25/MTok against 5.1's $10 base), and
// Claude Opus 5.6 / 5.5 and Claude Sonnet 5.6 / 5.5 at 0.05×
// ($0.20/MTok against a $4 base, $0.10/MTok against a $2 base). Those
// exceptions are what make the multiplier a per-model field rather than a
// constant — see withCacheRead.
const (
	cacheReadMult               = 0.10
	cacheReadMultFable51Up      = 0.025 // Fable / Mythos 5.1 and 5.2
	cacheReadMultOpusSonnet55Up = 0.05  // Opus / Sonnet 5.5 and 5.6
	cacheWrite5mMult            = 1.25
	cacheWrite1hMult            = 2.00
)

// webSearchPerReq is Anthropic's web-search charge: $10 per 1,000 searches =
// $0.01 per request, the same for every model. Web fetch has no extra charge.
const webSearchPerReq = 0.01

// StandardRates returns a Rates for the given base input/output prices with
// Anthropic's standard cache multipliers and web-search charge. It is the
// starting point for a model defined purely in the user's config, so specifying
// only the two base prices still yields correct cache accounting.
func StandardRates(input, output float64) Rates { return rates(input, output) }

// rates builds a Rates from base input/output prices, applying the standard
// cache multipliers and the flat web-search per-request charge.
func rates(input, output float64) Rates {
	return Rates{
		InputPerMTok:           input,
		OutputPerMTok:          output,
		CacheReadMultiplier:    cacheReadMult,
		CacheWrite1hMultiplier: cacheWrite1hMult,
		CacheWrite5mMultiplier: cacheWrite5mMult,
		WebSearchPerReq:        webSearchPerReq,
		// WebFetchPerReq stays 0 — web fetch has no additional charge.
		// Fast prices stay 0 — most models have no fast tier.
	}
}

// withFast marks a model as fast-mode capable at the given premium prices.
// The fast pair is per model: $16/$80 on Fable 5.2 / Mythos 5.2, $8/$40 on
// Opus 5.6 / 5.5, $10/$50 on Opus 5 / 4.8.
func withFast(r Rates, input, output float64) Rates {
	r.FastInputPerMTok = input
	r.FastOutputPerMTok = output
	return r
}

// withCacheRead overrides the cache-read multiplier for a model whose reads are
// priced off the standard 0.1× (Claude Fable / Mythos 5.2 and 5.1 at 0.025×,
// Claude Opus 5.6 / 5.5 and Sonnet 5.6 / 5.5 at 0.05×). The write multipliers and everything
// else stay as rates() set them.
func withCacheRead(r Rates, mult float64) Rates {
	r.CacheReadMultiplier = mult
	return r
}

// withLongContext gives a model a second price pair for requests whose prompt
// is longer than threshold tokens. Only Claude Haiku 5.5 has one: $0.50/$2.50
// over 100,000 prompt tokens, with the usual cache multipliers on top.
func withLongContext(r Rates, threshold int64, input, output float64) Rates {
	r.LongContextThreshold = threshold
	r.LongInputPerMTok = input
	r.LongOutputPerMTok = output
	return r
}

// VerifiedOn is the date the built-in table was last checked, column by column
// and footnotes included, against Anthropic's pricing page. `models` prints it
// so a reader can judge how stale the table may be.
const VerifiedOn = "2026-12-22"

// Default returns the built-in rate table.
//
// Prices are USD per 1M tokens, verified on VerifiedOn against Anthropic's live
// pricing page. Override or extend via config.toml [pricing]. Unknown models
// (including "<synthetic>") are absent by design → zero cost.
//
// Long context is flat except on Claude Haiku 5.5: the pricing page states
// Claude 4.6 and later models other than Haiku 5.5 include the full 1M context
// window at standard pricing — a 900k-token request costs the same per token
// as a 9k one. So a flat per-model rate is correct for them, and the "[1m]"
// variant tag is priced as the base model (confirmed empirically:
// claude-opus-4-8[1m] reconstructs at exactly $5/$25).
//
// Claude Haiku 5.5 is priced by prompt length: $0.10/$0.50 for a prompt of up
// to 100,000 tokens, $0.50/$2.50 for one over it. The prompt counts every
// input token — uncached input, cache reads and cache writes — and each
// request is priced on its own, so the tier is chosen per record. Its cache
// multipliers are the standard ones in both tiers ($0.125 / $0.20 / $0.01
// under the threshold, $0.625 / $1 / $0.05 over it). It has no fast tier.
//
// Claude Opus 5.6 and Claude Sonnet 5.6 carry the same prices as Opus 5.5 and
// Sonnet 5.5, column by column and footnote included. Opus 5.6 has the same
// $8/$40 fast pair; the page offers it on Claude Models on Google Cloud only,
// but a record says it ran fast, not where, so the published pair applies to
// any that does. Sonnet 5.6 has no fast tier.
//
// Claude Opus 5.5 is priced below Opus 5: $4/$20 with cache reads at 0.05×
// ($0.20/MTok, footnoted) and a $8/$40 fast tier. Neither the read multiplier
// nor the fast pair matches any earlier entry, so copying Opus 5 would be wrong
// on three terms.
//
// Claude Fable 5.2 / Mythos 5.2 are priced below 5.1: $8/$40, cache reads at
// the same footnoted 0.025× ($0.20/MTok), and — unlike any earlier Fable or
// Mythos — a fast tier, at $16/$80. Copying 5.1's entry would overstate every
// term by 25% and bill fast turns at half their price.
//
// Claude Fable 5.1 / Mythos 5.1 share Fable 5's $10/$50 and cache-write
// multipliers but charge cache reads at 0.025× ($0.25/MTok) — one of the
// pricing page's footnoted exceptions to the 0.1× rule. In a long agentic
// session cache reads dominate the token count, so this one multiplier moves
// the notional cost by roughly 2×; copying Fable 5's entry would be wrong.
//
// Claude Sonnet 5.5 is priced like Sonnet 5 ($2/$10) but, like Opus 5.5,
// charges cache reads at 0.05× ($0.10/MTok). The page listed it at the
// standard 0.1× ($0.20/MTok) when it was checked on 2026-09-29; it now lists
// $0.10 in the table and names Sonnet 5.5 in the footnote. Copying Sonnet 5's
// entry would double its cache reads. It has no fast tier.
//
// claude-sonnet-5 is $2/$10: the launch price was announced as introductory
// through 2026-08-31, but the pricing page now states the scheduled increase
// to $3/$15 will not occur, so $2/$10 is the standard price.
//
// Fast mode (`speed: "fast"`) is a premium tier offered on Fable 5.2 / Mythos
// 5.2 ($16/$80), Opus 5.6 / 5.5 ($8/$40) and Opus 5 ($10/$50). Opus 4.8 had it
// at $10/$50 too; the page no longer lists that row, and the pair stays here so
// that reprice does not halve the fast turns recorded while it was offered.
// Opus 4.7 rejects the request outright and Opus 4.6 silently serves it at
// standard speed and standard rates, so neither carries fast prices here — a
// fast-flagged record on any other model bills as standard.
func Default() Table {
	return Table{
		// Fable / Mythos tier — 5.1 and 5.2 have the cheaper cache reads, and
		// 5.2 additionally offers fast mode (see above).
		"claude-fable-5-2":  withFast(withCacheRead(rates(8, 40), cacheReadMultFable51Up), 16, 80),
		"claude-mythos-5-2": withFast(withCacheRead(rates(8, 40), cacheReadMultFable51Up), 16, 80),
		"claude-fable-5-1":  withCacheRead(rates(10, 50), cacheReadMultFable51Up),
		"claude-mythos-5-1": withCacheRead(rates(10, 50), cacheReadMultFable51Up),
		"claude-fable-5":    rates(10, 50),
		"claude-mythos-5":   rates(10, 50),
		// Opus tier — 5.6, 5.5, 5 and 4.8 additionally have fast prices.
		"claude-opus-5-6": withFast(withCacheRead(rates(4, 20), cacheReadMultOpusSonnet55Up), 8, 40),
		"claude-opus-5-5": withFast(withCacheRead(rates(4, 20), cacheReadMultOpusSonnet55Up), 8, 40),
		"claude-opus-5":   withFast(rates(5, 25), 10, 50),
		"claude-opus-4-8": withFast(rates(5, 25), 10, 50),
		"claude-opus-4-7": rates(5, 25),
		"claude-opus-4-6": rates(5, 25),
		"claude-opus-4-5": rates(5, 25),
		// Sonnet tier
		"claude-sonnet-5-6": withCacheRead(rates(2, 10), cacheReadMultOpusSonnet55Up),
		"claude-sonnet-5-5": withCacheRead(rates(2, 10), cacheReadMultOpusSonnet55Up),
		"claude-sonnet-5":   rates(2, 10),
		"claude-sonnet-4-6": rates(3, 15),
		"claude-sonnet-4-5": rates(3, 15),
		// Haiku tier — 5.5 has a long-context price pair (see above).
		"claude-haiku-5-5": withLongContext(rates(0.10, 0.50), 100_000, 0.50, 2.50),
		"claude-haiku-4-5": rates(1, 5),
		// Retired on the first-party API — kept so older transcripts are not
		// stored at $0. The pricing page still lists all but Haiku 3.5, whose
		// row is its last published price and whose ID puts the family last
		// (claude-3-5-haiku-20241022).
		"claude-opus-4-1":  rates(15, 75),
		"claude-opus-4":    rates(15, 75),
		"claude-sonnet-4":  rates(3, 15),
		"claude-3-5-haiku": rates(0.8, 4),
	}
}

// Lookup returns the rates for a model and whether it is known. It tries an
// exact match, then normalized variants — stripping a trailing variant tag like
// "[1m]" (1M-context) and/or a dated-snapshot suffix like "-20251001". So
// "claude-opus-4-8[1m]" and "claude-haiku-4-5-20251001" both resolve to their
// base alias. Unknown models (including "<synthetic>") report false → zero cost.
func (t Table) Lookup(model string) (Rates, bool) {
	for _, c := range candidates(model) {
		if r, ok := t[c]; ok {
			return r, true
		}
	}
	return Rates{}, false
}

// candidates returns the model plus its normalized forms, most-specific first.
func candidates(m string) []string {
	out := []string{m}
	if b := stripBracketSuffix(m); b != m {
		out = append(out, b)
	}
	for _, c := range append([]string{}, out...) {
		if d := stripDateSuffix(c); d != c {
			out = append(out, d)
		}
	}
	return out
}

// stripBracketSuffix removes a trailing "[...]" variant tag (e.g. "[1m]").
func stripBracketSuffix(m string) string {
	if strings.HasSuffix(m, "]") {
		if i := strings.LastIndexByte(m, '['); i > 0 {
			return m[:i]
		}
	}
	return m
}

// stripDateSuffix removes a trailing "-YYYYMMDD" or "@YYYYMMDD" snapshot suffix.
func stripDateSuffix(m string) string {
	for _, sep := range []byte{'-', '@'} {
		i := strings.LastIndexByte(m, sep)
		if i <= 0 || i != len(m)-9 { // need sep + exactly 8 trailing chars
			continue
		}
		allDigits := true
		for _, c := range m[i+1:] {
			if c < '0' || c > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return m[:i]
		}
	}
	return m
}
