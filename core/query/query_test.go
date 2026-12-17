package query

import (
	"testing"

	"github.com/nlink-jp/claude-usage-lens/core/model"
	"github.com/nlink-jp/claude-usage-lens/core/store"
)

// fakeRecords answers every query with the same records and keeps the filter.
type fakeRecords struct {
	recs []model.PricedRecord
	got  store.Filter
}

func (f *fakeRecords) Query(q store.Filter) ([]model.PricedRecord, error) {
	f.got = q
	return f.recs, nil
}

func TestLoad_AppliesEveryFilter(t *testing.T) {
	mk := func(id, ep, mdl, project string) model.PricedRecord {
		return model.PricedRecord{UsageRecord: model.UsageRecord{MessageID: id, Entrypoint: model.Entrypoint(ep), Model: mdl, Project: project}}
	}
	st := &fakeRecords{recs: []model.PricedRecord{
		mk("keep", "cli", "claude-opus-5", "/work/alpha"),
		mk("entrypoint", "sdk-py", "claude-opus-5", "/work/alpha"),
		mk("model", "cli", "claude-haiku-5-5", "/work/alpha"),
		mk("project", "cli", "claude-opus-5", "/work/beta"),
	}}
	got, err := Load(st, Range{Since: 1, Until: 9}, Filter{Source: model.SourceCode, Entrypoint: "cli", Model: "opus", Project: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].MessageID != "keep" {
		t.Errorf("got %+v, want only the record every filter keeps", got)
	}
	if want := (store.Filter{Since: 1, Until: 9, Source: model.SourceCode}); st.got != want {
		t.Errorf("store filter = %+v, want %+v", st.got, want)
	}
	if all, _ := Load(st, Range{}, Filter{}); len(all) != 4 {
		t.Errorf("no filter kept %d of 4", len(all))
	}
}

func TestParseSource(t *testing.T) {
	for in, want := range map[string]model.Source{"": "", "all": "", "code": model.SourceCode, "cowork": model.SourceCowork} {
		if got, err := ParseSource(in); err != nil || got != want {
			t.Errorf("ParseSource(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := ParseSource("web"); err == nil {
		t.Error("an unknown source must be an error")
	}
}
