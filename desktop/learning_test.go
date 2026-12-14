package main

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"
)

func candidateFixture(id, from, to string, age time.Duration) map[string]any {
	return map[string]any{"id": id, "original": from, "replacement": to, "state": "pending", "bundleId": "com.fixture.editor", "count": 1, "createdAt": time.Now().Add(-age).UnixMilli(), "v2Extension": "preserved"}
}
func seedCandidates(t *testing.T, s *store, cs ...map[string]any) {
	t.Helper()
	mustOK(t, s.set(learningQueue, map[string]any{"version": 1, "candidates": cs, "extension": "retained"}))
}
func reviewRow(t *testing.T, s *store, id string) learningRow {
	t.Helper()
	rows, err := s.learningRows()
	mustOK(t, err)
	for _, r := range rows {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("missing synthetic review row %s", id)
	return learningRow{}
}

func TestLearningScopeApprovalAndUndo(t *testing.T) {
	s := testStore(t)
	seedCandidates(t, s, candidateFixture("pending", "合成", "字詞", 0), candidateFixture("old", "過期", "忽略", 15*24*time.Hour))
	rows, err := s.learningRows()
	mustOK(t, err)
	if len(rows) != 1 {
		t.Fatal("expired candidate visible")
	}
	selected := rows[0]
	mustOK(t, s.decideLearning(selected.ID, selected.Token, "app"))
	if err = s.decideLearning(selected.ID, selected.Token, "global"); !errors.Is(err, errLearningStale) {
		t.Fatal("duplicate approval")
	}
	for _, tc := range []struct{ bundle, want string }{{"com.fixture.editor", "字詞"}, {"com.fixture.other", "合成"}, {"", "合成"}} {
		v, e := s.vocabulary(context.Background(), tc.bundle)
		mustOK(t, e)
		got, e := s.replaceWords("合成", v)
		mustOK(t, e)
		if got != tc.want {
			t.Fatal("scope was lost")
		}
	}
	var queue struct {
		Extension  string
		Candidates []struct{ State, V2Extension string }
	}
	mustOK(t, s.setting(learningQueue, &queue))
	if len(queue.Candidates) != 1 || queue.Candidates[0].State != "approved" || queue.Extension != "retained" || queue.Candidates[0].V2Extension != "preserved" {
		t.Fatal("queue extensions/state not preserved")
	}
	undo := reviewRow(t, s, "pending")
	var saved json.RawMessage
	mustOK(t, s.setting(learningRules, &saved))
	_, err = s.Exec("UPDATE settings SET value=json_set(value,'$.rules[0].revision',2) WHERE key=?", learningRules)
	mustOK(t, err)
	if e := s.decideLearning(undo.ID, undo.Token, "undo"); !errors.Is(e, errUndoConflict) {
		t.Fatal("undo overwrote edited rule")
	}
	mustOK(t, s.set(learningRules, saved))
	mustOK(t, s.decideLearning(undo.ID, undo.Token, "undo"))
	rows, err = s.learningRows()
	mustOK(t, err)
	if len(rows) != 0 {
		t.Fatal("undo receipt retained")
	}
}

func TestLearningGlobalConflictsAndRollback(t *testing.T) {
	s := testStore(t)
	seedCandidates(t, s, candidateFixture("first", "Alpha", "Beta", 0), candidateFixture("other", "ALPHA", "Gamma", 0))
	a := reviewRow(t, s, "first")
	_, err := s.Exec("CREATE TRIGGER reject_queue BEFORE UPDATE ON settings WHEN OLD.key='correction_learning_v1' BEGIN SELECT RAISE(ABORT,'fixture');END")
	mustOK(t, err)
	if s.decideLearning(a.ID, a.Token, "global") == nil {
		t.Fatal("failed transaction succeeded")
	}
	if count(t, s, "SELECT count(*) FROM dictionary") != 0 || count(t, s, "SELECT count(*) FROM settings WHERE key='correction_undo_v1'") != 0 || reviewRow(t, s, "first").Token != a.Token {
		t.Fatal("partial approval")
	}
	_, err = s.Exec("DROP TRIGGER reject_queue")
	mustOK(t, err)
	var group sync.WaitGroup
	success := make(chan bool, 2)
	for range 2 {
		group.Add(1)
		go func() { defer group.Done(); success <- s.decideLearning(a.ID, a.Token, "global") == nil }()
	}
	group.Wait()
	close(success)
	n := 0
	for ok := range success {
		if ok {
			n++
		}
	}
	if n != 1 {
		t.Fatal("expected one approval")
	}
	other := reviewRow(t, s, "other")
	if e := s.decideLearning(other.ID, other.Token, "global"); !errors.Is(e, errLearningConflict) {
		t.Fatal("case collision")
	}
	mustOK(t, s.decideLearning(other.ID, other.Token, "dismiss"))
	u := reviewRow(t, s, "first")
	_, err = s.Exec("UPDATE dictionary SET replacement='Edited'")
	mustOK(t, err)
	if !errors.Is(s.decideLearning(u.ID, u.Token, "undo"), errUndoConflict) {
		t.Fatal("edited global rule lost")
	}
	mustOK(t, s.removeEntry(1))
	rows, err := s.learningRows()
	mustOK(t, err)
	if len(rows) != 0 {
		t.Fatal("removed global left undo receipt")
	}
}

func TestLearningImportedGlobalReceiptAndStaleReview(t *testing.T) {
	s := testStore(t)
	entry := candidateFixture("new", "第一", "第二", 0)
	seedCandidates(t, s, entry)
	r := reviewRow(t, s, "new")
	entry["replacement"] = "第三"
	seedCandidates(t, s, entry)
	if !errors.Is(s.decideLearning(r.ID, r.Token, "app"), errLearningStale) {
		t.Fatal("stale decision")
	}
	_, err := s.Exec("ALTER TABLE dictionary ADD COLUMN extension TEXT DEFAULT 'legacy'")
	mustOK(t, err)
	_, err = s.Exec("INSERT INTO dictionary(id,original,replacement,category,enabled,created_at) VALUES(7,'第一','第二','',1,'2026-12-01 00:00:00')")
	mustOK(t, err)
	mustOK(t, s.set(learningUndo, json.RawMessage(`{"version":1,"records":[{"id":"old","source":"global","approved":{"id":7,"original":"第一","replacement":"第二","category":"","enabled":1,"created_at":"2026-12-01 00:00:00","extension":"legacy"}}]}`)))
	u := reviewRow(t, s, "old")
	_, err = s.Exec("UPDATE dictionary SET extension='changed' WHERE id=7")
	mustOK(t, err)
	if !errors.Is(s.decideLearning(u.ID, u.Token, "undo"), errUndoConflict) {
		t.Fatal("ignored legacy column")
	}
	_, err = s.Exec("UPDATE dictionary SET extension='legacy' WHERE id=7")
	mustOK(t, err)
	mustOK(t, s.decideLearning(u.ID, u.Token, "undo"))
	if count(t, s, "SELECT count(*) FROM dictionary") != 0 {
		t.Fatal("expired candidate receipt not usable")
	}
}

func TestLearningBoundsAndInvalidVersion(t *testing.T) {
	s := testStore(t)
	var records []map[string]any
	for i := 0; i < 102; i++ {
		records = append(records, candidateFixture(strconv.Itoa(i), "合成", "詞條", 0))
	}
	seedCandidates(t, s, records...)
	rows, err := s.learningRows()
	mustOK(t, err)
	if len(rows) != 100 || rows[0].ID != "2" || rows[99].ID != "101" {
		t.Fatal("candidate window differs from v2")
	}
	a := rows[0]
	mustOK(t, s.set(learningRules, map[string]any{"version": 2, "rules": []any{}}))
	if !errors.Is(s.decideLearning(a.ID, a.Token, "app"), errLearningStore) {
		t.Fatal("overwrote unsupported rule version")
	}
	if reviewRow(t, s, a.ID).Token != a.Token {
		t.Fatal("failed decision changed queue")
	}
}

func TestLearningUnicodeCaseConflict(t *testing.T) {
	s := testStore(t)
	seedCandidates(t, s, candidateFixture("unicode", "İz", "引述", 0))
	mustOK(t, s.putEntry(dictionaryEntry{Original: "i\u0307z", Replacement: "原詞", Enabled: false}))
	r := reviewRow(t, s, "unicode")
	if !errors.Is(s.decideLearning(r.ID, r.Token, "global"), errLearningConflict) {
		t.Fatal("v2 Unicode case conflict missed")
	}
	if count(t, s, "SELECT count(*) FROM dictionary") != 1 {
		t.Fatal("duplicate global rule")
	}
}
