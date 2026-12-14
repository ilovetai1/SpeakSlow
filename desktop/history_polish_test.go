package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestHistoryPreviewConfirmation(t *testing.T) {
	s := testStore(t)
	const id = 1
	_, err := s.Exec("INSERT INTO transcriptions(id,raw_text,text,processed_text,audio_path) VALUES(1,' 原文 ','定稿','舊定稿','fixture.wav'); INSERT INTO recording_commits VALUES('job',1)")
	mustOK(t, err)
	verify := func(raw, final string) {
		t.Helper()
		row, e := s.historyRevision(context.Background(), id)
		mustOK(t, e)
		if row.raw.String != raw || row.text.String != final || count(t, s, "SELECT count(*) FROM recording_commits WHERE transcription_id=1") != 1 {
			t.Fatal("history or receipt changed unexpectedly")
		}
	}
	requests := make(chan bool, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Messages []chatMessage }
		err := json.NewDecoder(r.Body).Decode(&body)
		requests <- err == nil && len(body.Messages) == 2 && body.Messages[0].Content == "fixture prompt" && body.Messages[1].Content == "<transcript>\n原文\n</transcript>"
		io.WriteString(w, `{"choices":[{"message":{"content":"  候選  "},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	mustOK(t, s.configureProvider("custom", server.URL+"/v1", "fixture", "fixture", "fast"))
	mustOK(t, s.set("transcript_polishing_prompt", "fixture prompt"))
	mustOK(t, s.set("enable_ai_optimization", false))
	mustOK(t, s.set("writing_profile", "auto"))
	mustOK(t, s.set("writing_profile_apps", map[string]string{"org.example.external": "email"}))
	var p historyPreviews
	start := func() string {
		t.Helper()
		type reply struct {
			token, text string
			err         error
		}
		out := make(chan reply, 1)
		key := p.start(s, "", id, "custom", func(token string, c historyComparison, err error) { out <- reply{token, c.Candidate, err} })
		select {
		case got := <-out:
			if got.err != nil || got.token != key || got.text != "候選" {
				t.Fatal("preview did not return the expected candidate")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("preview timed out")
		}
		if !<-requests {
			t.Fatal("wrong history baseline or context")
		}
		return key
	}
	key := start()
	verify(" 原文 ", "定稿")
	if !errors.Is(p.apply(s, 2, key), errPreviewInvalid) || !errors.Is(p.apply(s, id, "stale"), errPreviewInvalid) {
		t.Fatal("accepted wrong owner or row")
	}
	mustOK(t, p.apply(s, id, key))
	verify(" 原文 ", "候選")
	if !errors.Is(p.apply(s, id, key), errPreviewInvalid) {
		t.Fatal("token replay")
	}
	row, err := s.historyRevision(context.Background(), id)
	mustOK(t, err)
	if row.processed.Valid {
		t.Fatal("legacy processed_text not cleared")
	}
	key = start()
	_, err = s.Exec("UPDATE transcriptions SET updated_at='2040-01-01' WHERE id=1")
	mustOK(t, err)
	if !errors.Is(p.apply(s, id, key), errHistoryChanged) {
		t.Fatal("did not reject changed revision")
	}
	key = start()
	_, err = s.Exec("CREATE TRIGGER reject_preview BEFORE UPDATE ON transcriptions BEGIN SELECT RAISE(ABORT,'fixture'); END")
	mustOK(t, err)
	if p.apply(s, id, key) == nil || !errors.Is(p.apply(s, id, key), errPreviewInvalid) {
		t.Fatal("failed write reusable")
	}
	verify(" 原文 ", "候選")
	key = start()
	p.discard(key)
	if !errors.Is(p.apply(s, id, key), errPreviewInvalid) {
		t.Fatal("cancelled preview applicable")
	}
	if _, _, err = s.generateHistoryPreview(context.Background(), "", id, "ollama"); err == nil || err.Error() != "provider_changed" {
		t.Fatal("used a service different from displayed selection")
	}
}

func TestLegacyPreviewBaselineSurvivesConfirmation(t *testing.T) {
	s := testStore(t)
	_, err := s.Exec("INSERT INTO transcriptions(id,text,raw_text) VALUES(1,' 唯一原文 ',NULL)")
	mustOK(t, err)
	row, err := s.historyRevision(context.Background(), 1)
	mustOK(t, err)
	if row.baseline() != "唯一原文" {
		t.Fatal("missing legacy source")
	}
	mustOK(t, s.applyPolished(context.Background(), row, "新版定稿"))
	got, err := s.historyRevision(context.Background(), 1)
	mustOK(t, err)
	if got.raw.String != row.text.String || got.text.String != "新版定稿" {
		t.Fatal("lost legacy original")
	}
	_, err = s.Exec("DELETE FROM transcriptions WHERE id=1")
	mustOK(t, err)
	if !errors.Is(s.applyPolished(context.Background(), got, "其他"), errHistoryChanged) {
		t.Fatal("deleted row was accepted")
	}
	if _, err = s.historyRevision(context.Background(), 1); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("recreated deleted row")
	}
}

func TestHistoryPreviewCancellationReleasesRequest(t *testing.T) {
	s := testStore(t)
	_, e := s.Exec("INSERT INTO transcriptions(text) VALUES('原文')")
	mustOK(t, e)
	started, stopped := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		close(started)
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
		close(stopped)
	}))
	defer server.Close()
	mustOK(t, s.configureProvider("custom", server.URL, "fixture", "fixture", "fast"))
	var p historyPreviews
	published := make(chan bool, 1)
	key := p.start(s, "", 1, "custom", func(string, historyComparison, error) { published <- true })
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("request did not start")
	}
	done := p.discard(key)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker did not stop")
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("HTTP request still running")
	}
	if len(published) > 0 {
		t.Fatal("published after cancellation")
	}
}

func TestHistoryAppleManualPreview(t *testing.T) {
	resources := os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES")
	if runtime.GOOS != "darwin" || resources == "" {
		t.Skip("requires local Apple model")
	}
	s := testStore(t)
	_, e := s.Exec("INSERT INTO transcriptions(text,raw_text) VALUES('既有定稿','今天下午開會，請帶上測試用的筆記。')")
	mustOK(t, e)
	mustOK(t, s.set("enable_ai_optimization", false))
	mustOK(t, s.set("ai_provider", "apple_on_device"))
	r, text, e := s.generateHistoryPreview(context.Background(), resources, 1, "apple_on_device")
	mustOK(t, e)
	if strings.TrimSpace(text) == "" {
		t.Fatal("empty Apple candidate")
	}
	unchanged, e := s.historyRevision(context.Background(), 1)
	mustOK(t, e)
	if unchanged != r {
		t.Fatal("preview changed stored row")
	}
}

func TestModelWrapperOnlyRemovedFromPolishedContent(t *testing.T) {
	for _, pair := range [][2]string{
		{"以下是整理結果：\n```text\n測試。\n```", "測試。"},
		{"```\nHere is the result:\n測試。\n```", "測試。"},
		{"採購項目：\n甲、乙", "採購項目：\n甲、乙"},
		{"以下是結果", "以下是結果"},
	} {
		text, err := polishedContent(pair[0])
		if err != nil || text != pair[1] {
			t.Fatal("polished content differs from v2 wrapper contract")
		}
	}
	if _, err := polishedContent("```text\n```"); err == nil {
		t.Fatal("empty fenced reply accepted")
	}
}

func TestFastPolishBindsReceiptAndLegacyInitialValue(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	mustOK(t, s.set("ai_provider", "apple_on_device"))
	mustOK(t, s.set("enable_ai_optimization", true))
	_, err := s.Exec("CREATE TRIGGER legacy_empty AFTER INSERT ON transcriptions BEGIN UPDATE transcriptions SET processed_text='' WHERE id=NEW.id;END")
	mustOK(t, err)
	id := uid()
	var revision historyRevision
	fresh, err := s.record(ctx, id, "原文", "定稿", "", 64000, &revision)
	mustOK(t, err)
	if !fresh || !revision.processed.Valid || revision.processed.String != "" {
		t.Fatal("legacy initialization not captured")
	}
	other := uid()
	_, err = s.commit(ctx, other, "原文", "定稿", "", 64000)
	mustOK(t, err)
	var second int64
	mustOK(t, s.QueryRow("SELECT transcription_id FROM recording_commits WHERE job_id=?", other).Scan(&second))
	_, err = s.Exec("UPDATE recording_commits SET transcription_id=? WHERE job_id=?", second, id)
	mustOK(t, err)
	applied, err := s.applyFastPolish(ctx, id, revision, "候選")
	mustOK(t, err)
	if applied {
		t.Fatal("applied to a redirected receipt")
	}
	_, err = s.Exec("UPDATE recording_commits SET transcription_id=? WHERE job_id=?", revision.id, id)
	mustOK(t, err)
	applied, err = s.applyFastPolish(ctx, id, revision, "候選")
	mustOK(t, err)
	if !applied {
		t.Fatal("unchanged legacy row was rejected")
	}
}
