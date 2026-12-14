package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

const dictionaryPageSize = 50

var errRuleChanged = errors.New("dictionary_rule_changed")
var errRuleInvalid = errors.New("dictionary_rule_invalid")

type editableRule struct {
	Scope, ID, Token                        string
	Original, Replacement, Category, Bundle string
	Enabled                                 bool
}
type dictionaryPage struct {
	Rows []editableRule
	More bool
}

const globalRuleColumns = "id,original,replacement,COALESCE(category,''),COALESCE(enabled!=0,0)"

func globalEditorRow(row interface{ Scan(...any) error }) (editableRule, error) {
	var d dictionaryEntry
	if err := row.Scan(&d.ID, &d.Original, &d.Replacement, &d.Category, &d.Enabled); err != nil {
		return editableRule{}, err
	}
	snapshot, err := json.Marshal(d)
	if err != nil {
		return editableRule{}, err
	}
	return editableRule{Scope: "global", ID: strconv.FormatInt(d.ID, 10), Token: rowToken(snapshot), Original: d.Original, Replacement: d.Replacement, Category: d.Category, Enabled: d.Enabled}, nil
}

// Keep the AppKit result bounded. A scoped list is one versioned v2 setting;
// its array order is retained because it also resolves equal-length matches.
func (s *store) dictionaryPage(scope, query string, offset int) (dictionaryPage, error) {
	p := dictionaryPage{Rows: []editableRule{}}
	if offset < 0 {
		return p, errRuleInvalid
	}
	if scope == "global" {
		rows, err := s.Query("SELECT "+globalRuleColumns+` FROM dictionary
			WHERE ?='' OR instr(lower(original),lower(?))>0 OR instr(lower(replacement),lower(?))>0 OR instr(lower(category),lower(?))>0
			ORDER BY original,id LIMIT ? OFFSET ?`, query, query, query, query, dictionaryPageSize+1, offset)
		if err != nil {
			return p, err
		}
		defer rows.Close()
		for rows.Next() {
			if len(p.Rows) == dictionaryPageSize {
				p.More = true
				break
			}
			r, err := globalEditorRow(rows)
			if err != nil {
				return p, err
			}
			p.Rows = append(p.Rows, r)
		}
		return p, rows.Err()
	}
	if scope != "app" {
		return p, errRuleInvalid
	}
	tx, err := s.Begin()
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	list, rules, err := loadScopedRules(tx)
	if err != nil {
		return p, err
	}
	q := strings.ToLower(query)
	for i, r := range rules {
		if q != "" && !strings.Contains(strings.ToLower(r.Original), q) && !strings.Contains(strings.ToLower(r.Replacement), q) && !strings.Contains(strings.ToLower(r.Scope.BundleID), q) {
			continue
		}
		if offset > 0 {
			offset--
			continue
		}
		if len(p.Rows) == dictionaryPageSize {
			p.More = true
			break
		}
		p.Rows = append(p.Rows, editableRule{Scope: "app", ID: *r.ID, Token: rowToken(list.rows[i]), Original: r.Original, Replacement: r.Replacement, Bundle: r.Scope.BundleID, Enabled: *r.Enabled})
	}
	return p, nil
}

func (s *store) changeDictionary(action string, d editableRule) error {
	if action == "add" {
		if d.Scope != "global" || d.ID != "" || d.Token != "" {
			return errRuleInvalid
		}
		return s.putEntry(dictionaryEntry{Original: d.Original, Replacement: d.Replacement, Category: d.Category, Enabled: d.Enabled})
	}
	if (action != "edit" && action != "delete") || d.ID == "" || d.Token == "" {
		return errRuleInvalid
	}
	tx, err := s.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	switch d.Scope {
	case "global":
		id, err := strconv.ParseInt(d.ID, 10, 64)
		if err != nil {
			return errRuleInvalid
		}
		old, err := globalEditorRow(tx.QueryRow("SELECT "+globalRuleColumns+" FROM dictionary WHERE id=?", id))
		if errors.Is(err, sql.ErrNoRows) {
			return errRuleChanged
		}
		if err != nil {
			return err
		}
		if old.Token != d.Token {
			return errRuleChanged
		}
		if action == "delete" {
			err = deleteGlobalEntry(tx, id)
		} else {
			err = writeGlobalEntry(tx, dictionaryEntry{id, d.Original, d.Replacement, d.Category, d.Enabled})
		}
		if err != nil {
			return err
		}
	case "app":
		if err = changeScopedRule(tx, action, d); err != nil {
			return err
		}
	default:
		return errRuleInvalid
	}
	return tx.Commit()
}

func changeScopedRule(tx *sql.Tx, action string, d editableRule) error {
	list, rules, err := loadScopedRules(tx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(rules, func(r storedScopedRule) bool { return *r.ID == d.ID })
	if i < 0 || d.Token != rowToken(list.rows[i]) {
		return errRuleChanged
	}
	r := rules[i]
	if d.Bundle != r.Scope.BundleID {
		return errRuleChanged
	}
	if action == "delete" {
		list.rows = slices.Delete(list.rows, i, i+1)
		if err = forgetRuleReceipt(tx, "app", d.ID); err != nil {
			return err
		}
	} else {
		if !scopedTermPattern.MatchString(d.Original) || !scopedTermPattern.MatchString(d.Replacement) ||
			(*r.Revision+1)-*r.Revision != 1 {
			return errRuleInvalid
		}
		lower := cases.Lower(language.Und)
		key := lower.String(d.Original)
		for j, other := range rules {
			if j != i && other.Scope.BundleID == r.Scope.BundleID && lower.String(other.Original) == key {
				return errLearningConflict
			}
		}
		// Preserve scope, ID, source, and extension fields of imported rules.
		var obj map[string]json.RawMessage
		if err = json.Unmarshal(list.rows[i], &obj); err != nil {
			return err
		}
		obj["original"], _ = json.Marshal(d.Original)
		obj["replacement"], _ = json.Marshal(d.Replacement)
		obj["enabled"], _ = json.Marshal(d.Enabled)
		obj["revision"], _ = json.Marshal(*r.Revision + 1)
		list.rows[i], err = json.Marshal(obj)
		if err != nil {
			return err
		}
	}
	return list.save(tx)
}
