package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

var errDictionaryFile = errors.New("invalid_dictionary_file")
var csvDictionaryHeader = []string{"原始詞彙", "替換為", "分類", "啟用"}

type exchangeTerm struct {
	Original    string `json:"original"`
	Replacement string `json:"replacement"`
	Category    string `json:"category"`
	Enabled     int    `json:"enabled"`
}

type exchangeReport struct {
	Global, Scoped, Skipped, Removed, Excluded int
	Confirm, Token                             string
}

func fileKind(path string) (string, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if !filepath.IsAbs(path) || (ext != ".csv" && ext != ".json") {
		return "", errDictionaryFile
	}
	return ext, nil
}

func fileToken(path string, info os.FileInfo) string {
	st := info.Sys().(*syscall.Stat_t)
	sum := sha256.Sum256([]byte(fmt.Sprintf("%q:%d:%d:%d:%d", path, st.Dev, st.Ino, info.Size(), info.ModTime().UnixNano())))
	return hex.EncodeToString(sum[:])
}

// The official v2 CSV reader expects the first three fields in quotes even
// when they contain plain text. Escape embedded quotes for standard readers.
func writeDictionaryCSV(w *bufio.Writer, d exchangeTerm) error {
	for _, v := range []string{d.Original, d.Replacement, d.Category} {
		if _, err := fmt.Fprintf(w, "\"%s\",", strings.ReplaceAll(v, "\"", "\"\"")); err != nil {
			return err
		}
	}
	on := "否"
	if d.Enabled != 0 {
		on = "是"
	}
	_, err := fmt.Fprintln(w, on)
	return err
}

func (s *store) exportDictionary(ctx context.Context, path, token string) (r exchangeReport, err error) {
	kind, err := fileKind(path)
	if err != nil {
		return r, err
	}
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if token != "" {
			return r, errExportChanged
		}
		info = nil
	case err != nil:
		return r, err
	case !info.Mode().IsRegular():
		return r, errExportTarget
	case token == "":
		r.Confirm = "export"
		r.Token = fileToken(path, info)
		return r, nil
	case token != fileToken(path, info):
		return r, errExportChanged
	}
	err = publishExportFile(ctx, path, ".speakslow-dictionary-", nil, info, func(f *os.File) error {
		db, err := s.exchangeDB()
		if err != nil {
			return err
		}
		defer db.Close()
		conn, err := db.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		list, rules, err := loadScopedRules(tx)
		if err != nil {
			return err
		}
		w := bufio.NewWriter(f)
		if kind == ".json" {
			_, err = w.WriteString(`{"version":1,"global":[`)
		} else {
			_, err = fmt.Fprintln(w, strings.Join(csvDictionaryHeader, ","))
		}
		if err != nil {
			return err
		}
		order := "id DESC"
		var dated bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('dictionary') WHERE name='created_at' COLLATE NOCASE)").Scan(&dated); err != nil {
			return err
		}
		if dated {
			order = "created_at DESC,id"
		}
		if _, err = tx.ExecContext(ctx, "CREATE TEMP TABLE dictionary_output AS SELECT original,replacement,coalesce(category,'') AS category,coalesce(enabled!=0,0) AS enabled FROM dictionary ORDER BY "+order); err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		rows, err := conn.QueryContext(ctx, "SELECT original,replacement,category,enabled FROM temp.dictionary_output ORDER BY rowid")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d exchangeTerm
			if err = rows.Scan(&d.Original, &d.Replacement, &d.Category, &d.Enabled); err != nil {
				return err
			}
			if !utf8.ValidString(d.Original) || !utf8.ValidString(d.Replacement) || !utf8.ValidString(d.Category) {
				return errDictionaryFile
			}
			if kind == ".json" {
				b, err := json.Marshal(d)
				if err != nil {
					return err
				}
				if r.Global > 0 {
					if err = w.WriteByte(','); err != nil {
						return err
					}
				}
				if _, err = w.Write(b); err != nil {
					return err
				}
			} else if err = writeDictionaryCSV(w, d); err != nil {
				return err
			}
			r.Global++
		}
		if err = rows.Err(); err != nil {
			return err
		}
		if kind == ".json" {
			if _, err = w.WriteString(`],"scoped":[`); err != nil {
				return err
			}
			for i, raw := range list.rows {
				if err = ctx.Err(); err != nil {
					return err
				}
				if i > 0 {
					if err = w.WriteByte(','); err != nil {
						return err
					}
				}
				if _, err = w.Write(raw); err != nil {
					return err
				}
			}
			if _, err = w.WriteString("]}\n"); err != nil {
				return err
			}
			r.Scoped = len(rules)
		} else {
			r.Excluded = len(rules)
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		return w.Flush()
	})
	return r, err
}

func globalJSON(raw json.RawMessage) (d exchangeTerm, err error) {
	var obj struct {
		ID, Scope             json.RawMessage
		Original, Replacement *string
		Category              string
		Enabled               json.RawMessage
	}
	if !utf8.Valid(raw) || json.Unmarshal(raw, &obj) != nil || obj.Original == nil || obj.Replacement == nil || len(obj.Scope) != 0 {
		return d, errDictionaryFile
	}
	if len(obj.ID) > 0 {
		var id any
		if json.Unmarshal(obj.ID, &id) != nil {
			return d, errDictionaryFile
		}
		switch v := id.(type) {
		case nil, float64: // Optional legacy global row ID is not copied.
		case string:
			if strings.HasPrefix(v, "app:") {
				return d, errDictionaryFile
			}
		default:
			return d, errDictionaryFile
		}
	}
	d = exchangeTerm{*obj.Original, *obj.Replacement, obj.Category, 1}
	switch string(obj.Enabled) {
	case "", "true", "1":
	case "false", "0", "null":
		d.Enabled = 0
	default:
		var n float64
		if json.Unmarshal(obj.Enabled, &n) != nil || (n != 0 && n != 1) {
			return d, errDictionaryFile
		}
		d.Enabled = int(n)
	}
	return d, nil
}

// Stage parsed rows on a private connection before opening the transaction
// against the active dictionary. A slow input file cannot hold its write lock.
type exchangeImport struct {
	insert         *sql.Stmt
	global, scoped int
}

func (x *exchangeImport) addGlobal(d exchangeTerm) error {
	if strings.TrimSpace(d.Original) == "" || !utf8.ValidString(d.Original) || !utf8.ValidString(d.Replacement) || !utf8.ValidString(d.Category) {
		return errDictionaryFile
	}
	_, err := x.insert.Exec(d.Original, d.Replacement, d.Category, d.Enabled, nil)
	if err == nil {
		x.global++
	}
	return err
}

func removeGlobalReceipts(tx *sql.Tx) error {
	u, err := loadLearning(tx, learningUndo, "records")
	if err != nil {
		return err
	}
	kept := u.rows[:0]
	for _, raw := range u.rows {
		r, _, err := parseReceipt(raw)
		if err != nil {
			return err
		}
		if r.Source != "global" {
			kept = append(kept, raw)
		}
	}
	if len(kept) == len(u.rows) {
		return nil
	}
	u.rows = kept
	return u.save(tx)
}

func (x *exchangeImport) addScoped(raw json.RawMessage) error {
	var item struct {
		Original, Replacement string
		Enabled               *bool
		Scope                 json.RawMessage
	}
	var scope struct{ Kind, BundleID string }
	if !utf8.Valid(raw) || json.Unmarshal(raw, &item) != nil || item.Enabled == nil || !scopedTermPattern.MatchString(item.Original) ||
		!scopedTermPattern.MatchString(item.Replacement) || json.Unmarshal(item.Scope, &scope) != nil || scope.Kind != "app" || !bundleIDPattern.MatchString(scope.BundleID) {
		return errDictionaryFile
	}
	_, err := x.insert.Exec(item.Original, item.Replacement, "", *item.Enabled, []byte(item.Scope))
	if err == nil {
		x.scoped++
	}
	return err
}

func appendStagedRules(ctx context.Context, tx *sql.Tx, preview bool) error {
	list, current, err := loadScopedRules(tx)
	if err != nil {
		return err
	}
	lower := cases.Lower(language.Und)
	keys := make(map[[2]string]bool, len(current))
	for _, r := range current {
		keys[[2]string{r.Scope.BundleID, lower.String(r.Original)}] = true
	}
	rows, err := tx.QueryContext(ctx, "SELECT original,replacement,enabled,scope FROM temp.dictionary_input WHERE scope IS NOT NULL ORDER BY seq")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var orig, repl string
		var on bool
		var raw json.RawMessage
		if err = rows.Scan(&orig, &repl, &on, &raw); err != nil {
			return err
		}
		var scope struct{ BundleID string }
		if err = json.Unmarshal(raw, &scope); err != nil {
			return err
		}
		key := [2]string{scope.BundleID, lower.String(orig)}
		if keys[key] {
			return errLearningConflict
		}
		keys[key] = true
		if !preview {
			b, err := json.Marshal(map[string]any{"id": "app:" + uid(), "original": orig, "replacement": repl, "scope": raw, "enabled": on, "revision": 1, "source": "import"})
			if err != nil {
				return err
			}
			list.rows = append(list.rows, b)
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	if preview {
		return nil
	}
	return list.save(tx)
}

func (x *exchangeImport) jsonArray(ctx context.Context, d *json.Decoder, scoped bool) error {
	for d.More() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil {
			return errDictionaryFile
		}
		if scoped {
			if err := x.addScoped(raw); err != nil {
				return err
			}
		} else {
			term, err := globalJSON(raw)
			if err != nil {
				return err
			}
			if err = x.addGlobal(term); err != nil {
				return err
			}
		}
	}
	t, err := d.Token()
	if err != nil || t != json.Delim(']') {
		return errDictionaryFile
	}
	return nil
}
func (x *exchangeImport) readJSON(ctx context.Context, input io.Reader) error {
	d := json.NewDecoder(input)
	d.UseNumber()
	t, err := d.Token()
	if err != nil {
		return errDictionaryFile
	}
	switch t {
	case json.Delim('['):
		if err = x.jsonArray(ctx, d, false); err != nil {
			return err
		}
	case json.Delim('{'):
		seen := map[string]bool{}
		for d.More() {
			t, err = d.Token()
			key, ok := t.(string)
			if err != nil || !ok || seen[key] {
				return errDictionaryFile
			}
			seen[key] = true
			switch key {
			case "version":
				var v float64
				if d.Decode(&v) != nil || v != 1 {
					return errDictionaryFile
				}
			case "global", "scoped":
				t, err = d.Token()
				if err != nil || t != json.Delim('[') {
					return errDictionaryFile
				}
				if err = x.jsonArray(ctx, d, key == "scoped"); err != nil {
					return err
				}
			default:
				var extra json.RawMessage
				if err = d.Decode(&extra); err != nil {
					return errDictionaryFile
				}
			}
		}
		t, err = d.Token()
		if err != nil || t != json.Delim('}') || !seen["version"] || !seen["global"] || !seen["scoped"] {
			return errDictionaryFile
		}
	default:
		return errDictionaryFile
	}
	if _, err = d.Token(); err != io.EOF {
		return errDictionaryFile
	}
	return nil
}

// encoding/csv removes CR from *every* CRLF, even inside a quoted word.
// Protect just the embedded CR so terms survive an exact export/import.
// For well-formed CSV each escaped quote pair leaves quote parity unchanged;
// encoding/csv still does all field parsing and rejects invalid quoting.
type exactCSVReader struct {
	input          *bufio.Reader
	chunk          []byte
	quoted, lastCR bool
	terminal       error
}

func (r *exactCSVReader) Read(out []byte) (int, error) {
	if len(out) == 0 {
		return 0, nil
	}
	if len(r.chunk) == 0 {
		if r.terminal != nil {
			return 0, r.terminal
		}
		line, err := r.input.ReadSlice('\n')
		if err != nil && err != bufio.ErrBufferFull {
			r.terminal = err
		}
		if len(line) == 0 {
			return 0, err
		}
		if bytes.Count(line, []byte{'"'})%2 == 1 {
			r.quoted = !r.quoted
		}
		end := len(line) - 1
		crlf := line[end] == '\n' && (end > 0 && line[end-1] == '\r' || end == 0 && r.lastCR)
		r.lastCR = line[end] == '\r'
		r.chunk = line
		if r.quoted && crlf {
			r.chunk = make([]byte, len(line)+1)
			copy(r.chunk, line[:end])
			r.chunk[end], r.chunk[end+1] = '\r', '\n'
		}
	}
	n := copy(out, r.chunk)
	r.chunk = r.chunk[n:]
	return n, nil
}

func (x *exchangeImport) readCSV(ctx context.Context, input io.Reader) error {
	r := csv.NewReader(&exactCSVReader{input: bufio.NewReader(input)})
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil || !(slices.Equal(header, csvDictionaryHeader) || slices.Equal(header, csvDictionaryHeader[:3])) {
		return errDictionaryFile
	}
	for {
		if err = ctx.Err(); err != nil {
			return err
		}
		row, err := r.Read()
		if err == io.EOF {
			return nil
		}
		if err != nil || (len(row) != 3 && len(row) != 4) {
			return errDictionaryFile
		}
		enabled := 1
		if len(row) == 4 {
			switch strings.ToLower(strings.TrimSpace(row[3])) {
			case "是", "true", "1", "":
			case "否", "false", "0":
				enabled = 0
			default:
				return errDictionaryFile
			}
		}
		if err = x.addGlobal(exchangeTerm{row[0], row[1], row[2], enabled}); err != nil {
			return err
		}
	}
}

// Hash all global columns, including extension columns, in stable row order.
// The digest and source hash bind a replace confirmation to the reviewed data.
func globalDigest(ctx context.Context, tx *sql.Tx) (string, error) {
	schema, err := tx.QueryContext(ctx, "SELECT * FROM dictionary LIMIT 0")
	if err != nil {
		return "", err
	}
	cols, err := schema.Columns()
	schema.Close()
	if err != nil {
		return "", err
	}
	// Treat TEXT as raw bytes (including date columns) and retain its SQLite
	// type separately from BLOB. Driver date conversion must not erase edits.
	fields := make([]string, 0, 2*len(cols))
	for _, col := range cols {
		q := `"` + strings.ReplaceAll(col, `"`, `""`) + `"`
		fields = append(fields, "typeof("+q+")", "CASE WHEN typeof("+q+")='text' THEN CAST("+q+" AS BLOB) ELSE "+q+" END")
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+strings.Join(fields, ",")+" FROM dictionary ORDER BY id")
	if err != nil {
		return "", err
	}
	defer rows.Close()
	h := sha256.New()
	enc := json.NewEncoder(h)
	if err = enc.Encode(cols); err != nil {
		return "", err
	}
	values := make([]any, len(fields))
	dest := make([]any, len(fields))
	for i := range values {
		dest[i] = &values[i]
	}
	for rows.Next() {
		if err = rows.Scan(dest...); err != nil {
			return "", err
		}
		if err = enc.Encode(values); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), rows.Err()
}

func (s *store) importDictionary(ctx context.Context, path string, replace bool, confirm string) (r exchangeReport, err error) {
	kind, err := fileKind(path)
	if err != nil {
		return r, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return r, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return r, err
	}
	if !info.Mode().IsRegular() {
		return r, errDictionaryFile
	}
	db, err := s.exchangeDB()
	if err != nil {
		return r, err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return r, err
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, `CREATE TEMP TABLE dictionary_input(seq INTEGER PRIMARY KEY,original TEXT,replacement TEXT,category TEXT,enabled INTEGER,scope BLOB)`); err != nil {
		return r, err
	}
	stage, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return r, err
	}
	defer stage.Rollback()
	stmt, err := stage.PrepareContext(ctx, "INSERT INTO dictionary_input(original,replacement,category,enabled,scope) VALUES(?,?,?,?,?)")
	if err != nil {
		return r, err
	}
	defer stmt.Close()
	sum := sha256.New()
	reader := bufio.NewReader(io.TeeReader(importReader{ctx, f}, sum))
	if bom, _ := reader.Peek(3); bytes.Equal(bom, []byte{0xef, 0xbb, 0xbf}) {
		reader.Discard(3)
	}
	x := exchangeImport{insert: stmt}
	if kind == ".csv" {
		err = x.readCSV(ctx, reader)
	} else {
		err = x.readJSON(ctx, reader)
	}
	if err != nil {
		return r, err
	}
	if err = stage.Commit(); err != nil {
		return r, err
	}
	after, err := os.Stat(path)
	if err != nil {
		return r, err
	}
	if !os.SameFile(info, after) || info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) {
		return r, errExportChanged
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	preview := replace && confirm == ""
	r.Scoped = x.scoped
	if x.scoped > 0 {
		if err = appendStagedRules(ctx, tx, preview); err != nil {
			return r, err
		}
	}
	if replace {
		prior, err := globalDigest(ctx, tx)
		if err != nil {
			return r, err
		}
		expected := fileToken(path, info) + ":" + prior + ":" + hex.EncodeToString(sum.Sum(nil))
		if x.global > 0 {
			if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM dictionary").Scan(&r.Removed); err != nil {
				return r, err
			}
		}
		if preview {
			r.Global = x.global
			r.Confirm = "replace"
			r.Token = expected
			return r, nil
		}
		if expected != confirm {
			return r, errExportChanged
		}
	}
	if x.global > 0 {
		filter := "scope IS NULL"
		if replace {
			if err = removeGlobalReceipts(tx); err != nil {
				return r, err
			}
			if _, err = tx.ExecContext(ctx, "DELETE FROM dictionary"); err != nil {
				return r, err
			}
		} else {
			// Exact spelling, first occurrence, as in the old merge operation.
			filter += " AND seq IN (SELECT min(seq) FROM temp.dictionary_input WHERE scope IS NULL GROUP BY original) AND original NOT IN (SELECT original FROM main.dictionary WHERE original IS NOT NULL)"
		}
		res, err := tx.ExecContext(ctx, "INSERT INTO main.dictionary(original,replacement,category,enabled) SELECT original,replacement,category,enabled FROM temp.dictionary_input WHERE "+filter+" ORDER BY seq")
		if err != nil {
			return r, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return r, err
		}
		r.Global = int(n)
		r.Skipped = x.global - r.Global
	}
	return r, tx.Commit()
}

func (s *store) exchangeDB() (*sql.DB, error) {
	db, err := sql.Open("sqlite3", dbURI(filepath.Join(s.root, "candidate.sqlite3"), "mode=rw&_busy_timeout=5000&_foreign_keys=on"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA temp_store=FILE"); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}
