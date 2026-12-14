package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func fixtureRule(id, app, from, to string, enabled bool) map[string]any {
	return map[string]any{"id": id, "revision": 1, "original": from, "replacement": to, "enabled": enabled, "scope": map[string]string{"kind": "app", "bundleId": app}}
}

func TestScopedVocabularyFromV2Snapshot(t *testing.T) {
	s := testStore(t)
	const app = "org.example.target"
	for _, r := range []wordRule{{"alpha", "beta"}, {"beta", "done"}, {"more words", "more"}, {"a.b", "literal"}} {
		mustOK(t, s.putEntry(dictionaryEntry{Original: r.Original, Replacement: r.Replacement, Enabled: true}))
	}
	rules := []map[string]any{fixtureRule("one", app, "ALPHA", "beta", true), fixtureRule("two", app, "more", "third", true),
		fixtureRule("three", app, "beta", "hidden", false), fixtureRule("four", "org.other.target", "alpha", "other", true)}
	mustOK(t, s.set("scoped_dictionary_rules_v1", map[string]any{"version": 1, "rules": rules}))
	check := func(id, text, want, issue string) {
		t.Helper()
		v, e := s.vocabulary(context.Background(), id)
		mustOK(t, e)
		got, e := s.replaceWords(text, v)
		mustOK(t, e)
		if got != want || v.issue != issue {
			t.Fatal("incorrect dictionary result or scope status")
		}
	}
	check(app, "alpha BETA more words a.b", "beta done more literal", "")
	check("org.other.target", "Alpha", "other", "")
	check("", "alpha", "done", "")
	check("com.speakslow.v3.candidate", "alpha", "done", "")
	check("org.unknown.target", "alpha", "done", "")
	mustOK(t, s.set("context_app_denylist", []string{app}))
	check(app, "alpha", "done", "")
	mustOK(t, s.set("context_app_denylist", []string{}))
	delete(rules[3], "revision")
	mustOK(t, s.set("scoped_dictionary_rules_v1", map[string]any{"version": 1, "rules": rules}))
	check(app, "alpha", "done", "此 App 的字典資料無效，已使用通用字典")
}

func TestWritingProfilesAndSaveRollback(t *testing.T) {
	s := testStore(t)
	const app = "com.example.mail"
	check := func(bundle, want string) {
		t.Helper()
		got, e := writingInstruction(s, bundle, "base")
		mustOK(t, e)
		if got != want {
			t.Fatal("unexpected profile instruction")
		}
	}
	p, e := s.writingPreferences()
	mustOK(t, e)
	if p.Profile != "neutral" || len(p.Apps) != 0 || p.Instruction != polishInstruction {
		t.Fatal("fresh writing preferences changed")
	}
	check(app, "base")
	p = writingPreferences{Profile: "auto", Apps: map[string]string{app: "email"}, Instruction: "  precise prompt\n"}
	mustOK(t, s.saveWritingPreferences(p))
	tail := "不得改變數字、日期、人名、否定或技術術語。"
	check(app, "base\n寫作格式："+writingProfiles["email"]+tail)
	check("", "base")
	mustOK(t, s.set("context_app_denylist", []string{app}))
	check(app, "base")
	for _, style := range []string{"message", "note", "email"} {
		mustOK(t, s.set("writing_profile", style))
		check("", "base\n寫作格式："+writingProfiles[style]+tail)
	}
	_, e = s.Exec("CREATE TRIGGER reject_prompt BEFORE UPDATE ON settings WHEN NEW.key='transcript_polishing_prompt' BEGIN SELECT RAISE(ABORT,'fixture'); END")
	mustOK(t, e)
	if s.saveWritingPreferences(p) == nil {
		t.Fatal("save failure hidden")
	}
	p, e = s.writingPreferences()
	mustOK(t, e)
	if p.Profile != "email" || p.Apps[app] != "email" || p.Instruction != "precise prompt" {
		t.Fatal("partial update")
	}
	p.Instruction = " \n"
	if s.saveWritingPreferences(p) == nil {
		t.Fatal("empty prompt accepted")
	}
	p.Instruction = "fixture"
	p.Apps[app] = "auto"
	if s.saveWritingPreferences(p) == nil {
		t.Fatal("recursive mapping accepted")
	}
}

func TestOnlyResolvedStyleReachesProvider(t *testing.T) {
	s := testStore(t)
	const id = "org.fixture.private"
	const prompt = "test instruction"
	mustOK(t, s.saveWritingPreferences(writingPreferences{Profile: "auto", Apps: map[string]string{id: "note"}, Instruction: prompt}))
	mustOK(t, s.putEntry(dictionaryEntry{Original: "unspoken", Replacement: "private-vocabulary", Enabled: true}))
	mustOK(t, s.set("enable_ai_optimization", true))
	calls := make(chan []chatMessage, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages []chatMessage }
		if e := json.NewDecoder(r.Body).Decode(&req); e != nil {
			t.Error("invalid payload")
			w.WriteHeader(400)
			return
		}
		calls <- req.Messages
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"測試定稿"},"finish_reason":"stop"}]}`))
	}))
	defer server.Close()
	mustOK(t, s.configureProvider("custom", server.URL+"/v1", "fixture", "fixture", "wait_for_polished"))
	o, e := s.options()
	mustOK(t, e)
	o.words, e = s.vocabulary(context.Background(), id)
	mustOK(t, e)
	_, e = s.polishText(context.Background(), "", o, "合成文字")
	mustOK(t, e)
	m := <-calls
	if len(m) != 2 || !strings.HasPrefix(m[0].Content, prompt+"\n寫作格式："+writingProfiles["note"]) ||
		m[1].Content != "<transcript>\n合成文字\n</transcript>" || strings.Contains(m[0].Content, id) || strings.Contains(m[0].Content, "private-vocabulary") {
		t.Fatal("wrong payload boundary")
	}
}
