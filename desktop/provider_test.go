package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestConfiguredChatUsesOnlySelectedEndpoint(t *testing.T) {
	s := testStore(t)
	mustOK(t, s.set("enable_ai_optimization", true))
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/chat/completions" || r.Method != "POST" {
			t.Error("wrong route")
		}
		if r.Header.Get("Authorization") == "" {
			t.Error("missing authorization")
		}
		var b struct {
			Messages []chatMessage
			Model    string
		}
		if json.NewDecoder(r.Body).Decode(&b) != nil || b.Model != "synthetic" || len(b.Messages) != 2 {
			t.Error("wrong contract")
		}
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": chatMessage{"assistant", "測試結果"}, "finish_reason": "stop"}}})
	}))
	defer server.Close()
	mustOK(t, s.set("ai_base_url", server.URL+"/v1"))
	mustOK(t, s.set("ai_model", "synthetic"))
	mustOK(t, s.set("ai_api_key", "synthetic-test-value"))
	mustOK(t, s.set("ai_provider", "custom"))
	o, e := s.options()
	mustOK(t, e)
	got, e := s.polishText(context.Background(), "", o, "測試輸入")
	mustOK(t, e)
	if got != "測試結果" || calls != 1 {
		t.Fatal("missing response")
	}
	mustOK(t, s.set("ai_base_url", "http://example.invalid"))
	if _, e = s.polishText(context.Background(), "", o, "測試輸入"); e == nil {
		t.Fatal("unprotected remote endpoint")
	}
}

func TestProviderChangeDoesNotReuseKeyAcrossEndpoints(t *testing.T) {
	s := testStore(t)
	mustOK(t, s.configureProvider("custom", "https://first.invalid/v1", "test", "synthetic-test-value", "fast"))
	if s.configureProvider("custom", "https://second.invalid/v1", "test", "", "fast") == nil {
		t.Fatal("credential moved to new endpoint")
	}
	var endpoint string
	mustOK(t, s.setting("ai_base_url", &endpoint))
	if endpoint != "https://first.invalid/v1" {
		t.Fatal("partial update")
	}
	mustOK(t, s.configureProvider("custom", endpoint, "new-model", "", "wait_for_polished"))
	mustOK(t, s.configureProvider("apple_on_device", "", "", "", "fast"))
}

func TestIncompleteChatCannotReplaceBaseline(t *testing.T) {
	for _, tc := range []struct {
		provider, body string
		ok             bool
	}{
		{"custom", `{"choices":[{"message":{"content":"合成"},"finish_reason":"stop"}]}`, true},
		{"custom", `{"choices":[{"message":{"content":"合成"}}]}`, true},
		{"custom", `{"choices":[{"message":{"content":"片段"},"finish_reason":"content_filter"}]}`, false},
		{"custom", `{"choices":[{"message":{"content":"片段"},"finish_reason":null}]}`, false},
		{"custom", `{"choices":[{"message":{"content":"片段","refusal":"fixture"},"finish_reason":"stop"}]}`, false},
		{"custom", `{"choices":[{"message":{"content":"片段","tool_calls":[{}]}}]}`, false},
		{"custom", `{"choices":[{"message":{"content":"片段","function_call":{}}}]}`, false},
		{"custom", `{"error":{"message":"fixture"},"choices":[{"message":{"content":"片段"}}]}`, false},
		{"ollama", `{"done":true,"done_reason":"stop","message":{"content":"合成"}}`, true},
		{"ollama", `{"done":false,"message":{"content":"片段"}}`, false},
		{"ollama", `{"done":null,"message":{"content":"片段"}}`, false},
		{"ollama", `{"done":true,"done_reason":"length","message":{"content":"片段"}}`, false},
	} {
		content, err := completedChatReply(tc.provider, []byte(tc.body))
		if (err == nil) != tc.ok || (tc.ok && content != "合成") || (!tc.ok && content != "") {
			t.Fatal("unexpected completion classification")
		}
	}
}

func TestOrderlyQuitCommitStillHonorsReceiptsAndDiscard(t *testing.T) {
	s := testStore(t)
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errShutdown)
	id := uid()
	fresh, saved, err := s.commitFinalization(ctx, id, "原文", "已轉換的文字", "未採用的潤稿", "", 64000, nil)
	mustOK(t, err)
	if !fresh || saved != "已轉換的文字" {
		t.Fatal("incorrect shutdown baseline")
	}
	fresh, _, err = s.commitFinalization(ctx, id, "變更", "變更", "變更", "", 64000, nil)
	mustOK(t, err)
	if fresh || count(t, s, "SELECT count(*) FROM transcriptions WHERE raw_text='原文' AND text='已轉換的文字'") != 1 {
		t.Fatal("replayed shutdown changed history")
	}
	discarded := uid()
	_, err = s.Exec("INSERT INTO recording_discards(job_id) VALUES(?)", discarded)
	mustOK(t, err)
	_, _, err = s.commitFinalization(ctx, discarded, "原文", "定稿", "未完成", "", 64000, nil)
	if !errors.Is(err, errDiscard) {
		t.Fatal("discarded work committed on quit")
	}
	_, err = s.Exec("CREATE TRIGGER reject_final BEFORE INSERT ON recording_commits BEGIN SELECT RAISE(ABORT,'fixture');END")
	mustOK(t, err)
	_, _, err = s.commitFinalization(ctx, uid(), "原文", "定稿", "未完成", "", 64000, nil)
	if !errors.Is(err, errRecoverySync) || count(t, s, "SELECT count(*) FROM transcriptions") != 1 || count(t, s, "SELECT count(*) FROM recording_commits") != 1 {
		t.Fatal("failed shutdown transaction not rolled back")
	}
}
