package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/nlink-jp/claude-usage-lens/core/aggregate"
	"github.com/nlink-jp/claude-usage-lens/core/config"
	"github.com/nlink-jp/claude-usage-lens/core/platform"
	"github.com/nlink-jp/claude-usage-lens/core/pricing"
)

// The summary's unpriced line: absent when nothing is unpriced, otherwise the
// count with a per-model breakdown in a stable (sorted) order and the way out.
func TestPrintSummary_UnpricedLine(t *testing.T) {
	var buf bytes.Buffer
	printSummary(&buf, aggregate.Summary{Records: 3, UnpricedModels: map[string]int{}})
	if strings.Contains(buf.String(), "unpriced") {
		t.Errorf("no unpriced records must not print the line:\n%s", buf.String())
	}

	buf.Reset()
	printSummary(&buf, aggregate.Summary{
		Records: 3, UnpricedRecords: 3,
		UnpricedModels: map[string]int{"claude-zeta-1": 1, "claude-alpha-9": 2},
	})
	out := buf.String()
	if !strings.Contains(out, "unpriced: 3 record(s) stored at $0 — claude-alpha-9 (2), claude-zeta-1 (1)") {
		t.Errorf("unpriced line missing or unsorted:\n%s", out)
	}
	if !strings.Contains(out, "`reprice`") {
		t.Errorf("unpriced line must name the way out:\n%s", out)
	}
}

func TestResolveRoots_Precedence(t *testing.T) {
	def := platform.Roots{CodeRoot: "/os/code", CoworkRoot: "/os/cowork"}
	fromFile := &config.Config{Sources: config.Sources{
		CodeRoot:   "/file/code",
		CoworkRoot: "/file/cowork",
	}}

	// Nothing set anywhere → OS defaults.
	if got := resolveRoots(def, &config.Config{}, "", ""); got != def {
		t.Errorf("bare config changed the defaults: %+v", got)
	}

	// Config file beats the OS default.
	if got := resolveRoots(def, fromFile, "", ""); got.CodeRoot != "/file/code" {
		t.Errorf("config [sources] not applied: %+v", got)
	}

	// Flags beat the config file, per-field.
	got := resolveRoots(def, fromFile, "/flag/code", "")
	if got.CodeRoot != "/flag/code" {
		t.Errorf("--code-root should win over the config file, got %q", got.CodeRoot)
	}
	if got.CoworkRoot != "/file/cowork" {
		t.Errorf("unset --cowork-root should leave the config value, got %q", got.CoworkRoot)
	}

	// A blank flag is "not supplied", not "set to empty".
	if got := resolveRoots(def, fromFile, "   ", ""); got.CodeRoot != "/file/code" {
		t.Errorf("whitespace flag should be ignored, got %q", got.CodeRoot)
	}
}

func TestLongContextLabel(t *testing.T) {
	tbl := pricing.Default()
	if got := longContextLabel(tbl["claude-haiku-5-5"]); got != ">100k $0.50/$2.50" {
		t.Errorf("haiku-5-5 label = %q", got)
	}
	if got := longContextLabel(tbl["claude-opus-5-5"]); got != "—" {
		t.Errorf("flat model label = %q, want —", got)
	}
	r := tbl["claude-haiku-5-5"]
	r.LongContextThreshold = 123_456
	if got := longContextLabel(r); got != ">123456 $0.50/$2.50" {
		t.Errorf("non-round threshold label = %q", got)
	}
}
