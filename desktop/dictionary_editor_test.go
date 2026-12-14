package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
)

func TestScopedDictionaryEditingAndDeletion(t *testing.T) {
	s := testStore(t)
	seedCandidates(t, s, candidateFixture("one", "範例", "詞條", 0), candidateFixture("two", "衝突", "另外", 0))
	for _, id := range []string{"one", "two"} {
		r := reviewRow(t, s, id)
		mustOK(t, s.decideLearning(id, r.Token, "app"))
	}
	_, err := s.Exec("UPDATE settings SET value=json_set(value,'$.rules[0].extra','preserved','$.extension','retained') WHERE key=?", learningRules)
	mustOK(t, err)
	mustOK(t, s.putEntry(dictionaryEntry{Original: "範例", Replacement: "全域", Enabled: true}))
	load := func() editableRule {
		p, e := s.dictionaryPage("app", "範例", 0)
		mustOK(t, e)
		if len(p.Rows) != 1 {
			t.Fatal("missing scoped row")
		}
		return p.Rows[0]
	}
	apply := func(bundle, want string) {
		v, e := s.vocabulary(context.Background(), bundle)
		mustOK(t, e)
		got, e := s.replaceWords("範例", v)
		mustOK(t, e)
		if got != want {
			t.Fatal("wrong rule applied")
		}
	}
	apply("com.fixture.editor", "詞條")
	apply("com.fixture.other", "全域")
	old := load()
	d := old
	d.Original = "衝突"
	if !errors.Is(s.changeDictionary("edit", d), errLearningConflict) {
		t.Fatal("duplicate accepted")
	}
	d = old
	d.Original = "1"
	if !errors.Is(s.changeDictionary("edit", d), errRuleInvalid) {
		t.Fatal("invalid term accepted")
	}
	d = old
	d.Replacement = "新詞"
	d.Enabled = false
	mustOK(t, s.changeDictionary("edit", d))
	apply("com.fixture.editor", "全域")
	if !errors.Is(s.changeDictionary("delete", old), errRuleChanged) {
		t.Fatal("stale delete")
	}
	var doc struct {
		Extension string
		Rules     []struct {
			Revision      int
			Extra, Source string
		}
	}
	mustOK(t, s.setting(learningRules, &doc))
	if doc.Extension != "retained" || doc.Rules[0].Revision != 2 || doc.Rules[0].Extra != "preserved" || doc.Rules[0].Source != "passive" {
		t.Fatal("lost stored rule data")
	}
	undo := reviewRow(t, s, "one")
	if !errors.Is(s.decideLearning(undo.ID, undo.Token, "undo"), errUndoConflict) {
		t.Fatal("undo replaced edit")
	}
	d = load()
	d.Enabled = true
	mustOK(t, s.changeDictionary("edit", d))
	apply("com.fixture.editor", "新詞")
	apply("", "全域")
	d = load()
	_, err = s.Exec("CREATE TRIGGER reject_rules BEFORE UPDATE ON settings WHEN OLD.key='scoped_dictionary_rules_v1' BEGIN SELECT RAISE(ABORT,'fixture');END")
	mustOK(t, err)
	if s.changeDictionary("delete", d) == nil {
		t.Fatal("write failure accepted")
	}
	if load().Token != d.Token || reviewRow(t, s, "one").Token != undo.Token {
		t.Fatal("partial deletion")
	}
	_, err = s.Exec("DROP TRIGGER reject_rules")
	mustOK(t, err)
	mustOK(t, s.changeDictionary("delete", d))
	apply("com.fixture.editor", "全域")
	rows, err := s.learningRows()
	mustOK(t, err)
	if len(rows) != 1 || rows[0].ID != "two" {
		t.Fatal("wrong undo receipt removed")
	}
}

func TestDictionaryPagesAndGlobalEdits(t *testing.T) {
	s := testStore(t)
	for i := range 67 {
		mustOK(t, s.changeDictionary("add", editableRule{Scope: "global", Original: fmt.Sprintf("A%02d", i), Replacement: "詞", Category: "測試%_", Enabled: true}))
	}
	page, e := s.dictionaryPage("global", "%_", 0)
	mustOK(t, e)
	if !page.More || len(page.Rows) != 50 || page.Rows[0].Original != "A00" {
		t.Fatal("wrong first page")
	}
	last, e := s.dictionaryPage("global", "%_", 50)
	mustOK(t, e)
	if last.More || len(last.Rows) != 17 || last.Rows[0].Original != "A50" {
		t.Fatal("wrong last page")
	}
	old := last.Rows[0]
	edited := old
	edited.Replacement = ""
	edited.Enabled = false
	mustOK(t, s.changeDictionary("edit", edited))
	if !errors.Is(s.changeDictionary("delete", old), errRuleChanged) {
		t.Fatal("stale global write")
	}
	mustOK(t, s.set(learningRules, json.RawMessage(`{"version":2,"rules":[]}`)))
	if _, e = s.dictionaryPage("app", "", 0); !errors.Is(e, errLearningStore) {
		t.Fatal("invalid rules passed")
	}
	one, e := s.dictionaryPage("global", "a50", 0)
	mustOK(t, e)
	if len(one.Rows) != 1 || one.Rows[0].Enabled || one.Rows[0].Replacement != "" || one.Rows[0].Category != "測試%_" {
		t.Fatal("global entry unavailable")
	}
	mustOK(t, s.changeDictionary("delete", one.Rows[0]))
	if count(t, s, "SELECT count(*) FROM dictionary") != 66 {
		t.Fatal("wrong global deletion")
	}
}

func TestScopedAndGlobalCaseKeysMatchV2(t *testing.T) {
	s := testStore(t)
	const app = "com.fixture.editor"
	mustOK(t, s.putEntry(dictionaryEntry{Original: "iz", Replacement: "乙方", Enabled: true}))
	seedCandidates(t, s, candidateFixture("case", "İz", "甲方", 0))
	c := reviewRow(t, s, "case")
	mustOK(t, s.decideLearning(c.ID, c.Token, "app"))
	v, err := s.vocabulary(context.Background(), app)
	mustOK(t, err)
	got, err := s.replaceWords("İz iz IZ iZ", v)
	mustOK(t, err)
	if got != "甲方 乙方 乙方 乙方" {
		t.Fatal("distinct v2 case keys merged")
	}
}
