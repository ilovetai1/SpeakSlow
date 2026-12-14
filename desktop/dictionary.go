package main

import (
	"database/sql"
	"errors"
	"strings"
)

type dictionaryEntry struct {
	ID          int64  `json:"id"`
	Original    string `json:"original"`
	Replacement string `json:"replacement"`
	Category    string `json:"category"`
	Enabled     bool   `json:"enabled"`
}

func (s *store) entries() ([]dictionaryEntry, error) {
	rows, e := s.Query("SELECT id,original,replacement,COALESCE(category,''),enabled!=0 FROM dictionary ORDER BY original,id")
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	entries := make([]dictionaryEntry, 0)
	for rows.Next() {
		var d dictionaryEntry
		if e := rows.Scan(&d.ID, &d.Original, &d.Replacement, &d.Category, &d.Enabled); e != nil {
			return nil, e
		}
		entries = append(entries, d)
	}
	return entries, rows.Err()
}
func (s *store) putEntry(d dictionaryEntry) error {
	return writeGlobalEntry(s, d)
}

func writeGlobalEntry(w sqlWriter, d dictionaryEntry) error {
	if strings.TrimSpace(d.Original) == "" {
		return errors.New("missing_dictionary_term")
	}
	if d.ID == 0 {
		_, e := w.Exec("INSERT INTO dictionary(original,replacement,category,enabled) VALUES(?,?,?,?)", d.Original, d.Replacement, d.Category, d.Enabled)
		return e
	}
	res, e := w.Exec("UPDATE dictionary SET original=?,replacement=?,category=?,enabled=? WHERE id=?", d.Original, d.Replacement, d.Category, d.Enabled, d.ID)
	if e != nil {
		return e
	}
	n, e := res.RowsAffected()
	if e != nil {
		return e
	}
	if n != 1 {
		return errors.New("dictionary_entry_missing")
	}
	return nil
}
func (s *store) removeEntry(id int64) error {
	tx, e := s.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = deleteGlobalEntry(tx, id); e != nil {
		return e
	}
	return tx.Commit()
}

func deleteGlobalEntry(tx *sql.Tx, id int64) error {
	res, e := tx.Exec("DELETE FROM dictionary WHERE id=?", id)
	if e != nil {
		return e
	}
	n, e := res.RowsAffected()
	if e != nil {
		return e
	}
	if n != 1 {
		return errors.New("dictionary_entry_missing")
	}
	return forgetRuleReceipt(tx, "global", id)
}
