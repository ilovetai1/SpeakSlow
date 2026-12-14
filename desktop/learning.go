package main

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

const (
	learningQueue = "correction_learning_v1"
	learningUndo  = "correction_undo_v1"
	learningRules = "scoped_dictionary_rules_v1"
)

var (
	errLearningStore    = errors.New("learning_store_invalid")
	errLearningStale    = errors.New("candidate_unavailable")
	errLearningConflict = errors.New("rule_conflict")
	errUndoConflict     = errors.New("undo_conflict")
)

// Keep unrelated v2 records intact, including extension fields and the order
// of keys in rule snapshots that the v2 undo implementation compares.
type learningList struct {
	key, field string
	doc        map[string]json.RawMessage
	rows       []json.RawMessage
}

func loadLearning(tx *sql.Tx, key, field string) (*learningList, error) {
	l := &learningList{key: key, field: field}
	found, err := lookupSetting(tx, key, &l.doc)
	if err != nil {
		return nil, err
	}
	if !found {
		l.doc = map[string]json.RawMessage{"version": json.RawMessage("1")}
		l.rows = []json.RawMessage{}
		return l, nil
	}
	var version int
	if json.Unmarshal(l.doc["version"], &version) != nil || version != 1 ||
		json.Unmarshal(l.doc[field], &l.rows) != nil || l.rows == nil {
		return nil, errLearningStore
	}
	return l, nil
}

func (l *learningList) save(tx *sql.Tx) error {
	b, err := json.Marshal(l.rows)
	if err != nil {
		return err
	}
	l.doc[l.field] = b
	return writeSetting(tx, l.key, l.doc)
}

type correction struct {
	ID, Original, Replacement, BundleID, State string
	Count                                      int
	CreatedAt                                  *float64
}

func activeCorrections(tx *sql.Tx, now time.Time) (*learningList, []correction, error) {
	l, err := loadLearning(tx, learningQueue, "candidates")
	if err != nil {
		return nil, nil, err
	}
	kept := l.rows[:0]
	var candidates []correction
	seen := map[string]bool{}
	for _, raw := range l.rows {
		var c correction
		if json.Unmarshal(raw, &c) != nil || c.ID == "" || seen[c.ID] || !scopedTermPattern.MatchString(c.Original) ||
			!scopedTermPattern.MatchString(c.Replacement) || !bundleIDPattern.MatchString(c.BundleID) ||
			c.Count < 1 || c.CreatedAt == nil || !slices.Contains([]string{"pending", "approved", "dismissed", "undone"}, c.State) {
			return nil, nil, errLearningStore
		}
		seen[c.ID] = true
		if float64(now.UnixMilli())-*c.CreatedAt < float64((14 * 24 * time.Hour).Milliseconds()) {
			candidates = append(candidates, c)
			kept = append(kept, raw)
		}
	}
	start := max(0, len(kept)-100)
	l.rows = kept[start:]
	return l, candidates[start:], nil
}

type learningReceipt struct {
	ID       string          `json:"id"`
	Source   string          `json:"source"`
	Approved json.RawMessage `json:"approved"`
}

type learningRow struct {
	ID, Token, Original, Replacement, Bundle, State string
}

func rowToken(raw json.RawMessage) string {
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

func parseReceipt(raw json.RawMessage) (learningReceipt, learningRow, error) {
	var r learningReceipt
	var saved struct {
		Original, Replacement string
		Scope                 struct{ BundleID string }
		ID                    json.RawMessage
	}
	if json.Unmarshal(raw, &r) != nil || r.ID == "" || json.Unmarshal(r.Approved, &saved) != nil ||
		!scopedTermPattern.MatchString(saved.Original) || !scopedTermPattern.MatchString(saved.Replacement) {
		return r, learningRow{}, errLearningStore
	}
	switch r.Source {
	case "app":
		var id string
		if json.Unmarshal(saved.ID, &id) != nil || id == "" || !bundleIDPattern.MatchString(saved.Scope.BundleID) {
			return r, learningRow{}, errLearningStore
		}
	case "global":
		var id int64
		if json.Unmarshal(saved.ID, &id) != nil || id <= 0 {
			return r, learningRow{}, errLearningStore
		}
	default:
		return r, learningRow{}, errLearningStore
	}
	return r, learningRow{r.ID, rowToken(raw), saved.Original, saved.Replacement, saved.Scope.BundleID, "approved"}, nil
}

func (s *store) learningRows() ([]learningRow, error) {
	tx, err := s.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	q, cs, err := activeCorrections(tx, time.Now())
	if err != nil {
		return nil, err
	}
	rows := []learningRow{}
	for i, c := range cs {
		if c.State == "pending" {
			rows = append(rows, learningRow{c.ID, rowToken(q.rows[i]), c.Original, c.Replacement, c.BundleID, c.State})
		}
	}
	u, err := loadLearning(tx, learningUndo, "records")
	if err != nil {
		return nil, err
	}
	for _, raw := range u.rows {
		_, r, err := parseReceipt(raw)
		if err != nil {
			return nil, err
		}
		rows = append(rows, r)
	}
	return rows, nil
}

func setCorrectionState(q *learningList, i int, state string) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(q.rows[i], &obj); err != nil {
		return err
	}
	obj["state"], _ = json.Marshal(state)
	raw, err := json.Marshal(obj)
	if err == nil {
		q.rows[i] = raw
	}
	return err
}

// Bind the button to the version of the row displayed in the window. Re-read
// under the same transaction as the rule, undo receipt and queue state writes.
func (s *store) decideLearning(id, token, action string) error {
	tx, err := s.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q, cs, err := activeCorrections(tx, time.Now())
	if err != nil {
		return err
	}
	i := slices.IndexFunc(cs, func(c correction) bool { return c.ID == id })
	if action == "undo" {
		if err = undoLearning(tx, id, token); err != nil {
			return err
		}
		if i >= 0 {
			if cs[i].State != "approved" {
				return errUndoConflict
			}
			if err = setCorrectionState(q, i, "undone"); err != nil {
				return err
			}
		}
	} else {
		if i < 0 || cs[i].State != "pending" || rowToken(q.rows[i]) != token {
			return errLearningStale
		}
		state := "dismissed"
		if action != "dismiss" {
			if action != "app" && action != "global" {
				return errLearningStale
			}
			if err = approveLearning(tx, cs[i], action); err != nil {
				return err
			}
			state = "approved"
		}
		if err = setCorrectionState(q, i, state); err != nil {
			return err
		}
	}
	if err = q.save(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func approveLearning(tx *sql.Tx, c correction, scope string) error {
	u, err := loadLearning(tx, learningUndo, "records")
	if err != nil {
		return err
	}
	for _, raw := range u.rows {
		r, _, err := parseReceipt(raw)
		if err != nil {
			return err
		}
		if r.ID == c.ID {
			return errUndoConflict
		}
	}
	var approved json.RawMessage
	lower := cases.Lower(language.Und)
	original := lower.String(c.Original)
	if scope == "global" {
		rows, err := tx.Query("SELECT original FROM dictionary")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var term string
			if err = rows.Scan(&term); err != nil {
				return err
			}
			if lower.String(term) == original {
				return errLearningConflict
			}
		}
		if err = rows.Err(); err != nil {
			return err
		}
		if err = rows.Close(); err != nil {
			return err
		}
		res, err := tx.Exec("INSERT INTO dictionary(original,replacement,category) VALUES(?,?,'')", c.Original, c.Replacement)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		approved, err = globalRuleSnapshot(tx, id)
		if err != nil {
			return err
		}
	} else {
		l, rules, err := loadScopedRules(tx)
		if err != nil {
			return err
		}
		for _, r := range rules {
			if r.Scope.BundleID == c.BundleID && lower.String(r.Original) == original {
				return errLearningConflict
			}
		}
		approved, err = json.Marshal(map[string]any{"id": "app:" + uid(), "original": c.Original, "replacement": c.Replacement, "enabled": true, "scope": map[string]string{"kind": "app", "bundleId": c.BundleID}, "revision": 1, "source": "passive"})
		if err != nil {
			return err
		}
		l.rows = append(l.rows, approved)
		if err = l.save(tx); err != nil {
			return err
		}
	}
	record, err := json.Marshal(learningReceipt{c.ID, scope, approved})
	if err != nil {
		return err
	}
	u.rows = append(u.rows, record)
	return u.save(tx)
}

// better-sqlite3 records SELECT * in column order, including timestamps as
// strings. Build that same JSON in SQLite for both old and extended schemas.
func globalRuleSnapshot(tx *sql.Tx, id int64) (json.RawMessage, error) {
	rows, err := tx.Query("SELECT * FROM dictionary LIMIT 0")
	if err != nil {
		return nil, err
	}
	cols, err := rows.Columns()
	rows.Close()
	if err != nil {
		return nil, err
	}
	args := make([]any, 0, len(cols)+1)
	parts := make([]string, 0, len(cols))
	for _, col := range cols {
		parts = append(parts, `?,"`+strings.ReplaceAll(col, `"`, `""`)+`"`)
		args = append(args, col)
	}
	args = append(args, id)
	var raw []byte
	err = tx.QueryRow("SELECT json_object("+strings.Join(parts, ",")+") FROM dictionary WHERE id=?", args...).Scan(&raw)
	return raw, err
}

func sameRule(a, b json.RawMessage) bool {
	parse := func(raw json.RawMessage) (any, error) {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		var v any
		err := d.Decode(&v)
		return v, err
	}
	one, e := parse(a)
	two, f := parse(b)
	return e == nil && f == nil && reflect.DeepEqual(one, two)
}

func undoLearning(tx *sql.Tx, id, token string) error {
	u, err := loadLearning(tx, learningUndo, "records")
	if err != nil {
		return err
	}
	index := -1
	var receipt learningReceipt
	for i, raw := range u.rows {
		r, _, err := parseReceipt(raw)
		if err != nil {
			return err
		}
		if r.ID == id {
			if index >= 0 || rowToken(raw) != token {
				return errUndoConflict
			}
			index, receipt = i, r
		}
	}
	if index < 0 {
		return errUndoConflict
	}
	if receipt.Source == "global" {
		var saved struct{ ID int64 }
		if err = json.Unmarshal(receipt.Approved, &saved); err != nil {
			return err
		}
		current, err := globalRuleSnapshot(tx, saved.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return errUndoConflict
		}
		if err != nil {
			return err
		}
		if !sameRule(current, receipt.Approved) {
			return errUndoConflict
		}
		if _, err = tx.Exec("DELETE FROM dictionary WHERE id=?", saved.ID); err != nil {
			return err
		}
	} else {
		l, rules, err := loadScopedRules(tx)
		if err != nil {
			return err
		}
		var saved struct{ ID string }
		if err = json.Unmarshal(receipt.Approved, &saved); err != nil {
			return err
		}
		i := slices.IndexFunc(rules, func(r storedScopedRule) bool { return *r.ID == saved.ID })
		if i < 0 || !sameRule(l.rows[i], receipt.Approved) {
			return errUndoConflict
		}
		l.rows = slices.Delete(l.rows, i, i+1)
		if err = l.save(tx); err != nil {
			return err
		}
	}
	u.rows = slices.Delete(u.rows, index, index+1)
	return u.save(tx)
}

func loadScopedRules(tx *sql.Tx) (*learningList, []storedScopedRule, error) {
	l, err := loadLearning(tx, learningRules, "rules")
	if err != nil {
		return nil, nil, err
	}
	rules := make([]storedScopedRule, 0, len(l.rows))
	seen := map[string]bool{}
	for _, raw := range l.rows {
		var r storedScopedRule
		if json.Unmarshal(raw, &r) != nil || !r.valid() || seen[*r.ID] {
			return nil, nil, errLearningStore
		}
		seen[*r.ID] = true
		rules = append(rules, r)
	}
	return l, rules, nil
}

// v2 removes the undo receipt together with a manual dictionary deletion.
func forgetRuleReceipt(tx *sql.Tx, scope string, id any) error {
	u, err := loadLearning(tx, learningUndo, "records")
	if err != nil {
		return err
	}
	want, err := json.Marshal(id)
	if err != nil {
		return err
	}
	before := len(u.rows)
	kept := u.rows[:0]
	for _, raw := range u.rows {
		r, _, err := parseReceipt(raw)
		if err != nil {
			return err
		}
		if r.Source == scope {
			var saved struct{ ID json.RawMessage }
			if err = json.Unmarshal(r.Approved, &saved); err != nil {
				return err
			}
			if sameRule(saved.ID, want) {
				continue
			}
		}
		kept = append(kept, raw)
	}
	if len(kept) == before {
		return nil
	}
	u.rows = kept
	return u.save(tx)
}
