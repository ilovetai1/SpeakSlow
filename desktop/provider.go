package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"
)

var modelFence = regexp.MustCompile("^```[A-Za-z]*")
var modelPreamble = regexp.MustCompile(`(?i)(修正|優化|优化|以下|文本|結果|结果|根據|根据|如下|整理|here|following|result)`)

func unwrapModelFence(text string) string {
	text = modelFence.ReplaceAllString(strings.TrimSpace(text), "")
	return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(text), "```"))
}

// Match the 2.x polishing adapter's treatment of a model-supplied wrapper.
// ASR originals never pass through this step.
func polishedContent(text string) (string, error) {
	text = unwrapModelFence(text)
	first, rest, multiline := strings.Cut(text, "\n")
	first = strings.TrimSpace(first)
	if multiline && (strings.HasSuffix(first, ":") || strings.HasSuffix(first, "：")) && modelPreamble.MatchString(first) {
		text = rest
	}
	text = unwrapModelFence(text)
	if text == "" {
		return "", errors.New("invalid_response")
	}
	return text, nil
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (s *store) provider() (string, error) { return savedProvider(s) }
func savedProvider(reader settingsReader) (string, error) {
	var provider string
	if e := readSetting(reader, "ai_provider", &provider); e != nil {
		return "", e
	}
	if provider != "" {
		return provider, nil
	}
	base := "https://api.openai.com/v1"
	if e := readSetting(reader, "ai_base_url", &base); e != nil {
		return "", e
	}
	u, e := url.Parse(base)
	if e != nil {
		return "", errors.New("invalid_provider_url")
	}
	switch strings.ToLower(u.Hostname()) {
	case "127.0.0.1", "localhost":
		if u.Port() == "11434" {
			return "ollama", nil
		}
	case "api.deepseek.com":
		return "deepseek", nil
	case "generativelanguage.googleapis.com":
		return "gemini", nil
	case "api.openai.com":
		return "openai", nil
	}
	return "custom", nil
}
func (s *store) polishText(ctx context.Context, resources string, o options, baseline string) (string, error) {
	return s.requestPolish(ctx, resources, o, baseline, true)
}

// Manual history previews are explicitly requested by the user. Automatic
// output must also pass the persisted opt-in check for the selected service.
func (s *store) requestPolish(ctx context.Context, resources string, o options, baseline string, requireEnabled bool) (string, error) {
	if strings.TrimSpace(o.instruction) == "" {
		return "", errors.New("missing_polish_instruction")
	}
	switch o.provider {
	case "apple_on_device":
		if runtime.GOOS != "darwin" {
			return "", errors.New("provider_unavailable")
		}
	case "ollama", "openai", "deepseek", "gemini", "custom":
	default:
		return "", errors.New("provider_unavailable")
	}
	// Read the selected service, endpoint and credential from one DB snapshot.
	// A settings change during recording cannot pair one service with another key.
	tx, e := s.BeginTx(ctx, nil)
	if e != nil {
		return "", e
	}
	defer tx.Rollback()
	selected, e := savedProvider(tx)
	if e != nil || selected != o.provider {
		return "", errors.New("provider_changed")
	}
	if requireEnabled {
		enabled := false
		if e = readSetting(tx, "enable_ai_optimization", &enabled); e != nil || !enabled {
			return "", errors.New("polishing_disabled")
		}
	}
	instruction, err := writingInstruction(tx, o.words.bundle, o.instruction)
	if err != nil {
		return "", err
	}
	if o.provider == "apple_on_device" {
		if e = tx.Commit(); e != nil {
			return "", e
		}
		return applePolish(ctx, resources, instruction, baseline)
	}
	model := "gpt-3.5-turbo"
	if o.provider == "ollama" {
		model = ""
	}
	if e := readSetting(tx, "ai_model", &model); e != nil {
		return "", e
	}
	if model == "" {
		return "", errors.New("model_missing")
	}
	messages := []chatMessage{{"system", instruction}, {"user", "<transcript>\n" + baseline + "\n</transcript>"}}
	body := map[string]any{"model": model, "messages": messages, "stream": false}
	var endpoint string
	key := ""
	if o.provider == "ollama" {
		if utf8.RuneCountInString(baseline) > 500 {
			return "", errors.New("polish_input_limit")
		}
		body["keep_alive"] = "10m"

		body["options"] = map[string]any{"num_ctx": 2048, "temperature": 0}
	} else {
		endpoint = "https://api.openai.com/v1"
		if e := readSetting(tx, "ai_base_url", &endpoint); e != nil {
			return "", e
		}
		u, e := url.Parse(endpoint)
		if e != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return "", errors.New("invalid_provider_url")
		}
		loopback := u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()
		if u.Scheme != "https" && !(loopback && u.Scheme == "http") {
			return "", errors.New("provider_requires_tls")
		}
		u.Path = strings.TrimRight(u.Path, "/")
		if !strings.HasSuffix(u.Path, "/chat/completions") {
			u.Path += "/chat/completions"
		}
		endpoint = u.String()
		if e = readSetting(tx, "ai_api_key", &key); e != nil {
			return "", e
		}
		if key == "" {
			return "", errors.New("api_key_missing")
		}
		body["temperature"] = 0.3
		body["max_tokens"] = 2000
	}
	if e = tx.Commit(); e != nil {
		return "", e
	}
	if o.provider == "ollama" {
		return s.ollamaChat(ctx, model, body, requireEnabled)
	}
	b, e := json.Marshal(body)
	if e != nil {
		return "", errors.New("invalid_request")
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
	if e != nil {
		return "", errors.New("invalid_request")
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	client := http.Client{Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, e := client.Do(req)
	if e != nil {
		return "", polishTransportError(ctx, e, "provider_unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", errors.New("provider_request_failed")
	}
	reply, e := io.ReadAll(io.LimitReader(resp.Body, 1048577))
	if e != nil {
		return "", polishTransportError(ctx, e, "invalid_response")
	}
	if len(reply) > 1048576 {
		return "", errors.New("invalid_response")
	}
	return completedChatReply(o.provider, reply)
}

var errPolishIncomplete = errors.New("polish_incomplete")
var errPolishTimeout = errors.New("polish_timeout")

func polishTransportError(ctx context.Context, err error, fallback string) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return errPolishTimeout
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return errors.New(fallback)
}

type polishReplyMessage struct {
	chatMessage
	ToolCalls    []json.RawMessage `json:"tool_calls"`
	FunctionCall json.RawMessage   `json:"function_call"`
	Refusal      string            `json:"refusal"`
}

// Older compatible servers can omit completion metadata. Explicit partial,
// refused or tool-only responses must not become a replacement transcript.
func completedChatReply(provider string, reply []byte) (string, error) {
	var out struct {
		Error      json.RawMessage
		Message    polishReplyMessage
		Done       json.RawMessage
		DoneReason json.RawMessage `json:"done_reason"`
		Choices    []struct {
			Message      polishReplyMessage
			FinishReason json.RawMessage `json:"finish_reason"`
		}
	}
	if err := json.Unmarshal(reply, &out); err != nil {
		return "", errors.New("invalid_response")
	}
	if len(out.Error) > 0 && string(out.Error) != "null" {
		return "", errors.New("provider_request_failed")
	}
	var m polishReplyMessage
	var reason json.RawMessage
	if provider == "ollama" {
		if len(out.Done) > 0 && string(out.Done) != "true" {
			return "", errPolishIncomplete
		}
		m, reason = out.Message, out.DoneReason
	} else {
		if len(out.Choices) == 0 {
			return "", errors.New("invalid_response")
		}
		m, reason = out.Choices[0].Message, out.Choices[0].FinishReason
	}
	if len(reason) > 0 {
		var value string
		if json.Unmarshal(reason, &value) != nil || value != "stop" {
			return "", errPolishIncomplete
		}
	}
	if (m.Role != "" && m.Role != "assistant") || len(m.ToolCalls) > 0 ||
		(len(m.FunctionCall) > 0 && string(m.FunctionCall) != "null") || m.Refusal != "" {
		return "", errPolishIncomplete
	}
	return polishedContent(m.Content)
}

func polishFailureMessage(err error) string {
	if errors.Is(err, errLocalModel) {
		return "本機模型不可用，已保留辨識原文"
	}
	if errors.Is(err, errOllamaService) || err.Error() == "ollama_not_installed" || err.Error() == "ollama_start_timeout" {
		return "本機 Ollama 服務不可用，已保留辨識原文"
	}
	if errors.Is(err, errPolishTimeout) {
		return "潤稿逾時，已保留辨識原文"
	}
	if errors.Is(err, errPolishIncomplete) {
		return "潤稿未完成，已保留辨識原文"
	}
	return "潤稿失敗，已保留辨識原文"
}

// Changing an endpoint must not carry a saved credential to a different service.
// An empty password field preserves the key when the endpoint is unchanged.
func (s *store) configureProvider(provider, base, model, key, mode string) error {
	if mode != "fast" && mode != "wait_for_polished" {
		return errors.New("invalid_polish_mode")
	}
	tx, e := s.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	changes := map[string]string{"ai_provider": provider, "apple_polishing_output_mode": mode}
	switch provider {
	case "apple_on_device":
	case "ollama":
		if strings.TrimSpace(model) == "" {
			return errors.New("model_missing")
		}
		changes["ai_model"] = model
	case "openai", "deepseek", "gemini", "custom":
		u, e := url.Parse(strings.TrimRight(base, "/"))
		if e != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("invalid_provider_url")
		}
		if u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())) {
			return errors.New("provider_requires_tls")
		}
		if strings.TrimSpace(model) == "" {
			return errors.New("model_missing")
		}
		if key == "" {
			old := "https://api.openai.com/v1"
			if e := readSetting(tx, "ai_base_url", &old); e != nil {
				return e
			}
			if strings.TrimRight(old, "/") != u.String() {
				return errors.New("new_endpoint_needs_key")
			}
		}
		changes["ai_base_url"] = u.String()
		changes["ai_model"] = model
		if key != "" {
			changes["ai_api_key"] = key
		}
	default:
		return errors.New("invalid_provider")
	}
	for k, v := range changes {
		b, e := json.Marshal(v)
		if e != nil {
			return e
		}
		if _, e = tx.Exec("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=CURRENT_TIMESTAMP", k, string(b)); e != nil {
			return e
		}
	}
	return tx.Commit()
}
