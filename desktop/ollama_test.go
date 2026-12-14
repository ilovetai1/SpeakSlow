package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalOllamaModelGateAndPayload(t *testing.T) {
	s := testStore(t)
	var chats, unloads atomic.Int32
	var thinking atomic.Bool
	thinking.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("local endpoint received credentials")
		}
		switch r.URL.Path {
		case "/api/tags":
			io.WriteString(w, `{"models":[{"name":"fixture:latest","size":1234,"digest":"a"},{"name":"embedding","digest":"b"},{"name":"alias","digest":"c"},{"name":"named-cloud","digest":"d"},{"name":"remote-tag","digest":"e","remote_model":"upstream"},{"name":"local-alias","model":"upstream:cloud","digest":"g"},{"name":"other","digest":"f"}]}`)
		case "/api/show":
			var in struct{ Model string }
			mustDecode(t, r, &in)
			switch in.Model {
			case "fixture:latest", "other":
				caps := []string{"completion"}
				if thinking.Load() {
					caps = append(caps, "thinking")
				}
				json.NewEncoder(w).Encode(map[string]any{"capabilities": caps, "details": map[string]string{"parameter_size": "fixture-size", "quantization_level": "fixture-quant"}})
			case "embedding":
				io.WriteString(w, `{"capabilities":["embedding"]}`)
			case "alias":
				io.WriteString(w, `{"capabilities":["completion"],"remote_host":"remote.invalid"}`)
			default:
				t.Error("queried an excluded model")
				w.WriteHeader(404)
			}
		case "/api/chat":
			var in struct {
				Model, KeepAlive string
				Stream           bool
				Think            *bool
				Options          struct {
					NumCtx      int `json:"num_ctx"`
					Temperature float64
				}
				Messages []chatMessage
			}
			var payload map[string]json.RawMessage
			mustDecode(t, r, &payload)
			b, err := json.Marshal(payload)
			if err != nil || json.Unmarshal(b, &in) != nil {
				t.Error("invalid payload")
			}
			if in.Model != "fixture:latest" || string(payload["keep_alive"]) != `"10m"` || string(payload["stream"]) != "false" || in.Options.NumCtx != 2048 || in.Options.Temperature != 0 || len(in.Messages) != 2 || in.Messages[1].Content != "<transcript>\n合成文字\n</transcript>" {
				t.Error("wrong local chat contract")
			}
			if thinking.Load() != (in.Think != nil) || (in.Think != nil && *in.Think) {
				t.Error("wrong thinking flag")
			}
			chats.Add(1)
			io.WriteString(w, `{"done":true,"done_reason":"stop","message":{"role":"assistant","content":"合成定稿"}}`)
		case "/api/generate":
			var in map[string]any
			mustDecode(t, r, &in)
			if in["model"] != "fixture:latest" || in["keep_alive"] != float64(0) || in["stream"] != false {
				t.Error("unloaded unrelated model")
			}
			unloads.Add(1)
			io.WriteString(w, `{"done":true,"done_reason":"unload"}`)
		default:
			t.Error("unexpected local route")
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	s.ollama.origin = server.URL
	s.ollama.start = func() (*ollamaProcess, error) { t.Fatal("started over an external server"); return nil, nil }
	models, err := s.ollama.models(context.Background())
	mustOK(t, err)
	if len(models) != 2 || models[0].Details.Parameter != "fixture-size" || models[0].Size != 1234 {
		t.Fatal("model scope or metadata lost")
	}
	mustOK(t, s.selectLocalModel(context.Background(), "fixture", true))
	for _, name := range []string{"embedding", "alias", "named-cloud", "remote-tag", "local-alias", "missing", "cloud://x"} {
		if !errors.Is(s.selectLocalModel(context.Background(), name, true), errLocalModel) {
			t.Fatal("ineligible model selected")
		}
		mustOK(t, s.set("ai_model", name))
		o, err := s.options()
		mustOK(t, err)
		_, err = s.polishText(context.Background(), "", o, "合成文字")
		if !errors.Is(err, errLocalModel) {
			t.Fatal("imported local selection not rejected")
		}
	}
	if chats.Load() != 0 {
		t.Fatal("ineligible model received a transcript")
	}
	mustOK(t, s.selectLocalModel(context.Background(), "fixture", true))
	o, err := s.options()
	mustOK(t, err)
	for _, flag := range []bool{true, false} {
		thinking.Store(flag)
		got, e := s.polishText(context.Background(), "", o, "合成文字")
		mustOK(t, e)
		if got != "合成定稿" {
			t.Fatal("local result lost")
		}
	}
	if chats.Load() != 2 || unloads.Load() != 0 {
		t.Fatal("early release or missing request")
	}
	mustOK(t, s.disableLocalPolish())
	mustOK(t, s.ollama.release(false))
	if unloads.Load() != 1 {
		t.Fatal("external model release missing")
	}
	mustOK(t, s.ollama.release(true))
	if unloads.Load() != 1 {
		t.Fatal("repeated release")
	}
}

func mustDecode(t *testing.T, r *http.Request, v any) {
	t.Helper()
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		t.Errorf("JSON request failed: %T", err)
	}
}

func TestOllamaDisableDrainsBeforeUnloading(t *testing.T) {
	s := testStore(t)
	entered, aborted := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			io.WriteString(w, `{"models":[{"name":"one","digest":"a"}]}`)
		case "/api/show":
			io.WriteString(w, `{"capabilities":["completion"]}`)
		case "/api/chat":
			io.Copy(io.Discard, r.Body)
			close(entered)
			<-r.Context().Done()
			close(aborted)
		case "/api/generate":
			calls.Add(1)
			w.WriteHeader(503)
		}
	}))
	defer server.Close()
	s.ollama.origin = server.URL
	mustOK(t, s.selectLocalModel(context.Background(), "one", true))
	o, err := s.options()
	mustOK(t, err)
	done := make(chan error, 1)
	go func() { _, e := s.polishText(context.Background(), "", o, "合成"); done <- e }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("chat did not start")
	}
	mustOK(t, s.disableLocalPolish())
	if !errors.Is(s.ollama.release(false), errOllamaRelease) {
		t.Fatal("unconfirmed external unload was silent")
	}
	if !errors.Is(<-done, context.Canceled) || calls.Load() != 1 {
		t.Fatal("request stayed active")
	}
	select {
	case <-aborted:
	case <-time.After(time.Second):
		t.Fatal("external chat still connected")
	}
	p, err := s.ollamaPreferences()
	mustOK(t, err)
	if p.Enabled {
		t.Fatal("release failure re-enabled polishing")
	}
	mustOK(t, s.ollama.release(true))
	if calls.Load() != 1 {
		t.Fatal("quit unloaded external model")
	}
}

func TestOllamaConcurrentOwnedStartAndReuse(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	mustOK(t, err)
	addr := ln.Addr().String()
	mustOK(t, ln.Close())
	o := ollamaRuntime{origin: "http://" + addr}
	var starts atomic.Int32
	o.start = func() (*ollamaProcess, error) {
		starts.Add(1)
		l, err := net.Listen("tcp4", addr)
		if err != nil {
			return nil, err
		}
		h := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"models":[]}`) })}
		rd, wr, err := os.Pipe()
		if err != nil {
			l.Close()
			return nil, err
		}
		p := &ollamaProcess{wr, make(chan struct{})}
		go h.Serve(l)
		go func() { io.Copy(io.Discard, rd); rd.Close(); h.Close(); close(p.done) }()
		return p, nil
	}
	defer o.release(true)
	var g sync.WaitGroup
	for range 4 {
		g.Add(1)
		go func() {
			defer g.Done()
			if _, e := o.models(context.Background()); e != nil {
				t.Error("concurrent startup failed", e)
			}
		}()
	}
	g.Wait()
	if starts.Load() != 1 {
		t.Fatal("spawned multiple servers")
	}
	mustOK(t, o.release(false))
	if c, e := net.DialTimeout("tcp4", addr, 200*time.Millisecond); e == nil {
		c.Close()
		t.Fatal("owned listener survived release")
	}
}

func TestOllamaRejectsRedirectsAndRechecksSelection(t *testing.T) {
	s := testStore(t)
	var forwarded, chats atomic.Int32
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forwarded.Add(1) }))
	defer foreign.Close()
	var redirect atomic.Bool
	redirect.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			if redirect.Load() {
				http.Redirect(w, r, foreign.URL, 307)
				return
			}
			io.WriteString(w, `{"models":[{"name":"one","digest":"a"}]}`)
		case "/api/show":
			if e := s.set("ai_model", "other"); e != nil {
				t.Error(e)
			}
			io.WriteString(w, `{"capabilities":["completion"]}`)
		case "/api/chat":
			chats.Add(1)
		}
	}))
	defer server.Close()
	s.ollama.origin = server.URL
	s.ollama.start = func() (*ollamaProcess, error) { t.Fatal("incompatible listener treated as absent"); return nil, nil }
	if _, err := s.ollama.models(context.Background()); err == nil || forwarded.Load() != 0 {
		t.Fatal("redirect followed")
	}
	redirect.Store(false)
	mustOK(t, s.configureProvider("ollama", "", "one", "", "fast"))
	mustOK(t, s.set("enable_ai_optimization", true))
	o, err := s.options()
	mustOK(t, err)
	_, err = s.polishText(context.Background(), "", o, "合成")
	if err == nil || err.Error() != "provider_changed" || chats.Load() != 0 {
		t.Fatal("stale model received text")
	}
}

func TestOllamaStaleAutomaticRequestLeavesRuntimeIdle(t *testing.T) {
	s := testStore(t)
	mustOK(t, s.configureProvider("ollama", "", "fixture", "", "fast"))
	mustOK(t, s.set("enable_ai_optimization", true))
	mustOK(t, s.disableLocalPolish())
	var probes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		probes.Add(1)
		io.WriteString(w, `{"models":[]}`)
	}))
	defer server.Close()
	s.ollama.origin = server.URL

	// Simulate the committed configuration snapshot resuming after disable.
	_, err := s.ollamaChat(context.Background(), "fixture", nil, true)
	if err == nil || err.Error() != "polishing_disabled" || probes.Load() != 0 {
		t.Fatalf("disabled request touched runtime: probes=%d err=%v", probes.Load(), err)
	}
	mustOK(t, s.configureProvider("apple_on_device", "", "", "", "fast"))
	_, err = s.ollamaChat(context.Background(), "fixture", nil, false)
	if err == nil || err.Error() != "provider_changed" || probes.Load() != 0 {
		t.Fatalf("replaced provider touched runtime: probes=%d err=%v", probes.Load(), err)
	}
}

func TestOllamaCanceledCallerCannotAcquire(t *testing.T) {
	var o ollamaRuntime
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	lease, err := o.acquire(ctx, time.Minute)
	if lease != nil {
		o.finish(lease)
		t.Fatal("registered a cancelled request")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
