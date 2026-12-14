package main

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	sqlite3 "github.com/mattn/go-sqlite3"
)

func TestDictionaryFileRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := testStore(t)
	seedCandidates(t, s, candidateFixture("rule", "測試", "專用", 0))
	r := reviewRow(t, s, "rule")
	mustOK(t, s.decideLearning(r.ID, r.Token, "app"))
	d := dictionaryEntry{Original: " 測,試 ", Replacement: "\r\n引號\"詞", Category: "%_", Enabled: false}
	mustOK(t, s.putEntry(d))
	mustOK(t, s.putEntry(dictionaryEntry{Original: "刪除字", Enabled: true}))
	for _, ext := range []string{".json", ".csv"} {
		path := filepath.Join(t.TempDir(), "fixture"+ext)
		ex, e := s.exportDictionary(ctx, path, "")
		mustOK(t, e)
		if ex.Global != 2 || ex.Scoped+ex.Excluded != 1 {
			t.Fatal("incorrect exported scope counts")
		}
		dest := testStore(t)
		in, e := dest.importDictionary(ctx, path, false, "")
		mustOK(t, e)
		if in.Global != 2 || in.Scoped != ex.Scoped || in.Skipped != 0 {
			t.Fatal("round trip count mismatch")
		}
		page, e := dest.dictionaryPage("global", "%_", 0)
		mustOK(t, e)
		if len(page.Rows) != 1 || page.Rows[0].Original != d.Original || page.Rows[0].Replacement != d.Replacement || page.Rows[0].Enabled {
			t.Fatal("damaged quoted or disabled term")
		}
		q, e := dest.dictionaryPage("app", "", 0)
		mustOK(t, e)
		if ext == ".json" {
			if len(q.Rows) != 1 || q.Rows[0].Bundle != "com.fixture.editor" {
				t.Fatal("lost scope")
			}
			var rules struct {
				Rules []struct {
					ID, Source string
					Revision   int
				}
			}
			mustOK(t, dest.setting(learningRules, &rules))
			if rules.Rules[0].Source != "import" || rules.Rules[0].Revision != 1 {
				t.Fatal("did not establish imported rule identity")
			}
			if _, e = dest.importDictionary(ctx, path, false, ""); !errors.Is(e, errLearningConflict) {
				t.Fatal("scoped conflict ignored")
			}
		} else {
			if len(q.Rows) != 0 {
				t.Fatal("CSV acquired app scope")
			}
			again, e := dest.importDictionary(ctx, path, false, "")
			mustOK(t, e)
			if again.Skipped != 2 || again.Global != 0 {
				t.Fatal("merge changed matching terms")
			}
		}
	}
}

func TestDictionaryFileReplaceAndRollback(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	seedCandidates(t, s, candidateFixture("g", "全域", "保留", 0), candidateFixture("a", "專用", "範例", 0))
	for id, mode := range map[string]string{"g": "global", "a": "app"} {
		r := reviewRow(t, s, id)
		mustOK(t, s.decideLearning(r.ID, r.Token, mode))
	}
	file := filepath.Join(t.TempDir(), "input.json")
	write := func(content string) { mustOK(t, os.WriteFile(file, []byte(content), 0600)) }
	write(`[{"original":"下一筆","replacement":"新的"}]`)
	preview := func() exchangeReport {
		r, e := s.importDictionary(ctx, file, true, "")
		mustOK(t, e)
		if r.Confirm != "replace" {
			t.Fatal("preview absent")
		}
		return r
	}
	r := preview()
	if r.Removed != 1 || r.Global != 1 || count(t, s, "SELECT count(*) FROM dictionary WHERE original='全域'") != 1 {
		t.Fatal("invalid preview")
	}
	mustOK(t, s.putEntry(dictionaryEntry{Original: "稍後加入", Replacement: "保留", Enabled: true}))
	if _, e := s.importDictionary(ctx, file, true, r.Token); !errors.Is(e, errExportChanged) {
		t.Fatal("stale destination confirmation")
	}
	r = preview()
	write(`[{"original":"來源已變更","replacement":"新詞"}]`)
	if _, e := s.importDictionary(ctx, file, true, r.Token); !errors.Is(e, errExportChanged) {
		t.Fatal("stale source confirmation")
	}
	r = preview()
	_, e := s.Exec("CREATE TRIGGER reject_dictionary BEFORE INSERT ON dictionary BEGIN SELECT RAISE(ABORT,'fixture');END")
	mustOK(t, e)
	if _, e = s.importDictionary(ctx, file, true, r.Token); e == nil {
		t.Fatal("partial replace accepted")
	}
	if count(t, s, "SELECT count(*) FROM dictionary") != 2 || reviewRow(t, s, "g").State != "approved" {
		t.Fatal("replace did not roll back")
	}
	_, e = s.Exec("DROP TRIGGER reject_dictionary")
	mustOK(t, e)
	done, e := s.importDictionary(ctx, file, true, r.Token)
	mustOK(t, e)
	if done.Removed != 2 || done.Global != 1 || count(t, s, "SELECT count(*) FROM dictionary") != 1 || reviewRow(t, s, "a").State != "approved" {
		t.Fatal("incorrect replacement")
	}
	rows, e := s.learningRows()
	mustOK(t, e)
	if len(rows) != 1 {
		t.Fatal("dangling global undo receipt")
	}
	write(`{"version":1,"scoped":[],"global":[]}`)
	r = preview()
	if r.Removed != 0 {
		t.Fatal("empty source clears globals")
	}
	_, e = s.importDictionary(ctx, file, true, r.Token)
	mustOK(t, e)
	if count(t, s, "SELECT count(*) FROM dictionary") != 1 {
		t.Fatal("empty replace was destructive")
	}
}

func TestDictionaryFileRejectsMalformedInputs(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	dir := t.TempDir()
	for _, bad := range []string{
		`[{"original":"前項","replacement":"初值"},{"original":"後項","replacement":"錯誤","scope":null}]`,
		`[{"original":"來源","replacement":"誤放","id":"app:x"}]`,
		`[{"original":"來源","replacement":"誤放","id":["app:x"]}]`,
		`{"global":[{"original":"前項","replacement":"初值"}],"scoped":[],"version":2}`,
		`{"global":[],"scoped":null,"version":1}`, `{"global":[],"global":[],"scoped":[],"version":1}`,
		`{"global":[],"scoped":[{"original":"詞彙","replacement":"文字","scope":{"kind":"app","bundleId":"bad"},"enabled":true}],"version":1}`,
		`[{"original":"前項","replacement":"初值"}]{}`,
	} {
		p := filepath.Join(dir, "bad.json")
		mustOK(t, os.WriteFile(p, []byte(bad), 0600))
		if _, e := s.importDictionary(ctx, p, false, ""); !errors.Is(e, errDictionaryFile) {
			t.Fatal("malformed input not rejected")
		}
	}
	p := filepath.Join(dir, "bad.csv")
	mustOK(t, os.WriteFile(p, []byte("原始詞彙,替換為,分類,啟用\n好詞,原值,,是\n壞詞,新值,,unknown\n"), 0600))
	if _, e := s.importDictionary(ctx, p, false, ""); !errors.Is(e, errDictionaryFile) {
		t.Fatal("invalid CSV switch accepted")
	}
	if count(t, s, "SELECT count(*) FROM dictionary") != 0 {
		t.Fatal("partial import visible")
	}
}

func TestDictionaryFileOverwriteAndCancel(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "dict.csv")
	mustOK(t, os.WriteFile(p, []byte("reviewed"), 0600))
	r, e := s.exportDictionary(ctx, p, "")
	mustOK(t, e)
	mustOK(t, os.WriteFile(p, []byte("changed after inspection"), 0600))
	if _, e = s.exportDictionary(ctx, p, r.Token); !errors.Is(e, errExportChanged) {
		t.Fatal("stale overwrite")
	}
	r, e = s.exportDictionary(ctx, p, "")
	mustOK(t, e)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, e = s.exportDictionary(cancelled, p, r.Token); !errors.Is(e, context.Canceled) {
		t.Fatal("cancel accepted")
	}
	data, e := os.ReadFile(p)
	mustOK(t, e)
	if string(data) != "changed after inspection" {
		t.Fatal("changed reviewed destination")
	}
	_, e = s.exportDictionary(ctx, p, r.Token)
	mustOK(t, e)
	data, e = os.ReadFile(p)
	mustOK(t, e)
	if string(data) != strings.Join(csvDictionaryHeader, ",")+"\n" {
		t.Fatal("wrong empty CSV")
	}
}

func TestDiskFullDictionaryExportKeepsDestination(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	work, e := os.MkdirTemp(smallTestVolume(t), "dictionary-")
	mustOK(t, e)
	defer os.RemoveAll(work)
	p := filepath.Join(work, "reviewed.json")
	mustOK(t, os.WriteFile(p, []byte("existing"), 0600))
	body := strings.Repeat("x", 1<<20)
	for i := 0; i < 40; i++ {
		mustOK(t, s.putEntry(dictionaryEntry{Original: "詞", Replacement: body, Enabled: true}))
	}
	r, e := s.exportDictionary(ctx, p, "")
	mustOK(t, e)
	_, e = s.exportDictionary(ctx, p, r.Token)
	if !errors.Is(e, syscall.ENOSPC) {
		t.Fatal("expected real ENOSPC", e)
	}
	data, e := os.ReadFile(p)
	mustOK(t, e)
	list, e := os.ReadDir(work)
	mustOK(t, e)
	if string(data) != "existing" || len(list) != 1 {
		t.Fatal("failed export leaked or replaced output")
	}
}

func TestDictionaryV2BOMAndDuplicates(t *testing.T) {
	s := testStore(t)
	file := filepath.Join(t.TempDir(), "input.json")
	ctx := context.Background()
	data := []json.RawMessage{json.RawMessage(`{"original":"合成","replacement":"第一","enabled":false}`), json.RawMessage(`{"original":"合成","replacement":"第二"}`)}
	b, e := json.Marshal(data)
	mustOK(t, e)
	mustOK(t, os.WriteFile(file, append([]byte{0xef, 0xbb, 0xbf}, b...), 0600))
	r, e := s.importDictionary(ctx, file, false, "")
	mustOK(t, e)
	if r.Global != 1 || r.Skipped != 1 || count(t, s, "SELECT count(*) FROM dictionary WHERE replacement='第一' AND enabled=0") != 1 {
		t.Fatal("wrong duplicate merge order")
	}
}

func TestDiskFullDictionaryReplaceRestoresRulesAndUndo(t *testing.T) {
	root, err := os.MkdirTemp(smallTestVolume(t), "replace-")
	mustOK(t, err)
	defer os.RemoveAll(root)
	s, err := openStore(root)
	mustOK(t, err)
	defer s.Close()
	seedCandidates(t, s, candidateFixture("old", "舊詞", "詞條", 0))
	c := reviewRow(t, s, "old")
	mustOK(t, s.decideLearning(c.ID, c.Token, "global"))
	receipt := reviewRow(t, s, "old")

	// Keep the source outside the capacity-limited volume. The real ENOSPC
	// must occur publishing the dictionary transaction, after staging succeeds.
	path := filepath.Join(t.TempDir(), "large.json")
	file, err := os.Create(path)
	mustOK(t, err)
	_, err = file.WriteString("[")
	mustOK(t, err)
	body := strings.Repeat("x", 1<<20)
	for i := 0; i < 40; i++ {
		if i > 0 {
			_, err = file.WriteString(",")
			mustOK(t, err)
		}
		row, err := json.Marshal(exchangeTerm{Original: "新詞", Replacement: body, Enabled: 1})
		mustOK(t, err)
		_, err = file.Write(row)
		mustOK(t, err)
	}
	_, err = file.WriteString("]")
	mustOK(t, err)
	mustOK(t, file.Close())
	r, err := s.importDictionary(context.Background(), path, true, "")
	mustOK(t, err)
	if r.Removed != 1 || r.Global != 40 {
		t.Fatal("incorrect full-volume preview")
	}
	_, err = s.importDictionary(context.Background(), path, true, r.Token)
	var sqliteErr sqlite3.Error
	if !errors.As(err, &sqliteErr) || sqliteErr.Code != sqlite3.ErrFull {
		t.Fatal("expected real SQLite full", err)
	}
	reopened, err := openStore(root)
	mustOK(t, err)
	defer reopened.Close()
	if count(t, reopened, "SELECT count(*) FROM dictionary") != 1 ||
		count(t, reopened, "SELECT count(*) FROM dictionary WHERE original='舊詞' AND replacement='詞條'") != 1 ||
		reviewRow(t, reopened, "old").Token != receipt.Token {
		t.Fatal("full disk damaged original dictionary or undo")
	}
	t.Log("sqlite_full=true reopened_global_rows=1 original_undo_receipts=1")
}

func TestDictionaryCSVPreservesEmbeddedLineEndingsAcrossChunks(t *testing.T) {
	for n := 0; n < 35; n++ {
		value := strings.Repeat("a", n) + "\"\r\n第二行\n其餘"
		raw := "\"" + strings.ReplaceAll(value, "\"", "\"\"") + "\",x\r\n"
		r := csv.NewReader(&exactCSVReader{input: bufio.NewReaderSize(strings.NewReader(raw), 16)})
		entry, err := r.Read()
		mustOK(t, err)
		if len(entry) != 2 || entry[0] != value || entry[1] != "x" {
			t.Fatal("CSV chunk boundary altered a term")
		}
	}
}
