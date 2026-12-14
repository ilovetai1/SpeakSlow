package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const localOllama = "http://127.0.0.1:11434"

var cloudTag = regexp.MustCompile(`(?i)(^|[:_-])cloud($|[:_-])`)
var errLocalModel = errors.New("local_model_unavailable")
var errOllamaService = errors.New("ollama_service_unavailable")
var errOllamaRelease = errors.New("ollama_release_failed")

type ollamaDetails struct {
	Parameter    string `json:"parameter_size"`
	Quantization string `json:"quantization_level"`
}
type ollamaModel struct {
	Name        string        `json:"name"`
	Size        int64         `json:"size"`
	Digest      string        `json:"digest"`
	Details     ollamaDetails `json:"details"`
	Thinking    bool          `json:"thinking"`
	Model       string        `json:"model,omitempty"`
	RemoteModel string        `json:"remote_model,omitempty"`
	RemoteHost  string        `json:"remote_host,omitempty"`
}
type ollamaLease struct {
	context.Context
	cancel context.CancelFunc
	done   chan struct{}
}
type ollamaProcess struct {
	control io.WriteCloser
	done    chan struct{}
}

// Only the process started through this instance's control pipe is owned.
// Existing services never receive a process signal.
type ollamaRuntime struct {
	mu        sync.Mutex
	owned     *ollamaProcess
	active    map[*ollamaLease]bool
	used      map[string]string // exact model and digest submitted for chat
	releasing *ollamaRelease
	closed    bool
	// Tests use a private loopback HTTP server without occupying the system port.
	origin string
	start  func() (*ollamaProcess, error)
}

func (o *ollamaRuntime) base() string {
	if o.origin != "" {
		return o.origin
	}
	return localOllama
}
func (o *ollamaRuntime) acquire(parent context.Context, limit time.Duration) (*ollamaLease, error) {
	ctx, cancel := context.WithTimeout(parent, limit)
	for {
		o.mu.Lock()
		wait := o.releasing
		if err := ctx.Err(); err != nil {
			o.mu.Unlock()
			cancel()
			return nil, err
		}
		if o.closed {
			o.mu.Unlock()
			cancel()
			return nil, context.Canceled
		}
		if wait == nil {
			l := &ollamaLease{ctx, cancel, make(chan struct{})}
			if o.active == nil {
				o.active = make(map[*ollamaLease]bool)
			}
			o.active[l] = true
			o.mu.Unlock()
			return l, nil
		}
		o.mu.Unlock()
		select {
		case <-wait.done:
		case <-ctx.Done():
			cancel()
			return nil, ctx.Err()
		}
	}
}
func (o *ollamaRuntime) finish(l *ollamaLease) {
	l.cancel()
	o.mu.Lock()
	delete(o.active, l)
	close(l.done)
	o.mu.Unlock()
}

func (o *ollamaRuntime) request(ctx context.Context, path string, body any, limit int64) ([]byte, error) {
	var input io.Reader
	method := "GET"
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		input = bytes.NewReader(data)
		method = "POST"
	}
	req, err := http.NewRequestWithContext(ctx, method, o.base()+path, input)
	if err != nil {
		return nil, errOllamaService
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound && (path == "/api/show" || path == "/api/chat") {
		return nil, errLocalModel
	}
	if resp.StatusCode/100 != 2 {
		return nil, errOllamaService
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit || !json.Valid(data) {
		return nil, errors.New("invalid_response")
	}
	return data, nil
}
func (o *ollamaRuntime) tags(ctx context.Context, timeout time.Duration) ([]ollamaModel, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	data, err := o.request(ctx, "/api/tags", nil, 1<<20)
	if err != nil {
		return nil, err
	}
	var reply struct{ Models []ollamaModel }
	if json.Unmarshal(data, &reply) != nil || reply.Models == nil {
		return nil, errOllamaService
	}
	for i := range reply.Models {
		if reply.Models[i].Name == "" {
			reply.Models[i].Name = reply.Models[i].Model
		}
	}
	return reply.Models, nil
}
func (o *ollamaRuntime) ensure(ctx context.Context) ([]ollamaModel, error) {
	models, err := o.tags(ctx, 1500*time.Millisecond)
	if err == nil {
		return models, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// A busy or incompatible listener is not evidence that the port is free.
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return nil, errOllamaService
	}
	o.mu.Lock()
	if ctx.Err() != nil || o.closed || o.releasing != nil {
		o.mu.Unlock()
		return nil, context.Canceled
	}
	err = nil
	child := o.owned
	if child != nil {
		select {
		case <-child.done:
			child = nil
			o.owned = nil
		default:
		}
	}
	if child == nil {
		start := o.start
		if start == nil {
			start = startOwnedOllama
		}
		child, err = start()
		if err == nil {
			o.owned = child
			o.used = nil // The previous external listener is gone.
		}
	}
	o.mu.Unlock()
	if err != nil {
		return nil, err
	}
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-probe.Done():
			o.mu.Lock()
			if o.owned == child && len(o.active) == 1 {
				child.control.Close()
			}
			o.mu.Unlock()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("ollama_start_timeout")
		case <-child.done:
			// A concurrently started external daemon may have won the bind.
			if m, e := o.tags(ctx, 500*time.Millisecond); e == nil {
				return m, nil
			}
			return nil, errOllamaService
		case <-tick.C:
			if m, e := o.tags(probe, 500*time.Millisecond); e == nil {
				return m, nil
			}
		}
	}
}

func localModelName(name string) bool {
	return name != "" && strings.TrimSpace(name) == name && !strings.ContainsAny(name, "\x00\r\n\t ") &&
		!strings.Contains(name, "://") && !cloudTag.MatchString(name)
}
func (o *ollamaRuntime) inspect(ctx context.Context, m ollamaModel) (ollamaModel, bool, error) {
	if !localModelName(m.Name) || (m.Model != "" && !localModelName(m.Model)) || m.RemoteModel != "" || m.RemoteHost != "" {
		return m, false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	data, err := o.request(ctx, "/api/show", map[string]string{"model": m.Name}, 8<<20)
	if err != nil {
		return m, false, err
	}
	var show struct {
		Capabilities []string
		RemoteModel  string `json:"remote_model"`
		RemoteHost   string `json:"remote_host"`
		Details      ollamaDetails
	}
	if json.Unmarshal(data, &show) != nil {
		return m, false, errOllamaService
	}
	if show.RemoteModel != "" || show.RemoteHost != "" || !slices.Contains(show.Capabilities, "completion") {
		return m, false, nil
	}
	if show.Details.Parameter != "" {
		m.Details.Parameter = show.Details.Parameter
	}
	if show.Details.Quantization != "" {
		m.Details.Quantization = show.Details.Quantization
	}
	m.Thinking = slices.Contains(show.Capabilities, "thinking")
	return m, true, nil
}
func (o *ollamaRuntime) models(ctx context.Context) ([]ollamaModel, error) {
	l, err := o.acquire(ctx, 20*time.Second)
	if err != nil {
		return nil, err
	}
	defer o.finish(l)
	tags, err := o.ensure(l)
	if err != nil {
		return nil, err
	}
	list := []ollamaModel{}
	for _, m := range tags {
		item, ok, e := o.inspect(l, m)
		if e != nil {
			return nil, e
		}
		if ok {
			list = append(list, item)
		}
	}
	return list, l.Err()
}
func (o *ollamaRuntime) selected(ctx context.Context, name string) (ollamaModel, error) {
	if !localModelName(name) {
		return ollamaModel{}, errLocalModel
	}
	tags, err := o.ensure(ctx)
	if err != nil {
		return ollamaModel{}, err
	}
	for _, m := range tags {
		if m.Name == name || (m.Name == name+":latest" && !strings.Contains(name, ":")) {
			m, ok, e := o.inspect(ctx, m)
			if e != nil {
				return m, e
			}
			if ok {
				return m, nil
			}
			break
		}
	}
	return ollamaModel{}, errLocalModel
}
func (s *store) ollamaChat(ctx context.Context, model string, body map[string]any, enabled bool) (string, error) {
	o := &s.ollama
	l, err := o.acquire(ctx, 60*time.Second)
	if err != nil {
		return "", err
	}
	defer o.finish(l)
	// A request may have waited for a prior release after reading its settings.
	// Check before discovery, which can start a local service.
	if err = s.checkLocalSelection(l, model, enabled); err != nil {
		return "", err
	}
	m, err := o.selected(l, model)
	if err != nil {
		return "", ollamaIssue(l, err)
	}
	// Discovery may take several seconds. Recheck the selection and opt-in
	// before any request containing transcript text leaves the app.
	if err = s.checkLocalSelection(l, model, enabled); err != nil {
		return "", err
	}
	body["model"] = m.Name
	if m.Thinking {
		body["think"] = false
	}
	o.mu.Lock()
	if l.Err() != nil {
		o.mu.Unlock()
		return "", l.Err()
	}
	if o.owned != nil {
		select {
		case <-o.owned.done:
			o.owned = nil
		default:
		}
	}
	if o.owned == nil {
		if o.used == nil {
			o.used = map[string]string{}
		}
		o.used[m.Name] = m.Digest
	}
	o.mu.Unlock()
	data, err := o.request(l, "/api/chat", body, 1<<20)
	if err != nil {
		return "", ollamaIssue(l, err)
	}
	if l.Err() != nil {
		return "", l.Err()
	}
	if err = s.checkLocalSelection(l, model, enabled); err != nil {
		return "", err
	}
	return completedChatReply("ollama", data)
}
func (s *store) checkLocalSelection(l context.Context, model string, enabled bool) error {
	tx, err := s.BeginTx(l, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	p, err := savedProvider(tx)
	if err != nil {
		return err
	}
	var current string
	if err = readSetting(tx, "ai_model", &current); err != nil {
		return err
	}
	var on bool
	if err = readSetting(tx, "enable_ai_optimization", &on); err != nil {
		return err
	}
	if p != "ollama" || current != model {
		return errors.New("provider_changed")
	}
	if enabled && !on {
		return errors.New("polishing_disabled")
	}
	return tx.Commit()
}

func ollamaIssue(ctx context.Context, err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errPolishTimeout
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, errLocalModel) || errors.Is(err, errOllamaService) || err.Error() == "ollama_not_installed" || err.Error() == "ollama_start_timeout" {
		return err
	}
	return errOllamaService
}

type ollamaRelease struct {
	done chan struct{}
	err  error
}

func (o *ollamaRuntime) beginRelease(shutdown bool) *ollamaRelease {
	o.mu.Lock()
	defer o.mu.Unlock()
	if shutdown {
		o.closed = true
	}
	if o.releasing != nil {
		return o.releasing
	}
	if len(o.active) == 0 && len(o.used) == 0 && o.owned == nil {
		return nil
	}
	work := &ollamaRelease{done: make(chan struct{})}
	o.releasing = work
	var pending []chan struct{}
	for l := range o.active {
		l.cancel()
		pending = append(pending, l.done)
	}
	go func() {
		for _, d := range pending {
			<-d
		}
		o.mu.Lock()
		child := o.owned
		o.owned = nil
		used := o.used
		o.used = nil
		stopping := o.closed
		o.mu.Unlock()
		if child != nil {
			child.control.Close()
			<-child.done
		} else if !stopping {
			work.err = o.unload(used)
		}
		o.mu.Lock()
		if work.err != nil {
			o.used = used
		}
		o.releasing = nil
		close(work.done)
		o.mu.Unlock()
	}()
	return work
}
func (o *ollamaRuntime) release(shutdown bool) error {
	if work := o.beginRelease(shutdown); work != nil {
		<-work.done
		return work.err
	}
	return nil
}
func (o *ollamaRuntime) unload(used map[string]string) error {
	if len(used) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tags, err := o.tags(ctx, time.Second)
	if err != nil {
		return errOllamaRelease
	}
	for _, m := range tags {
		if digest, ok := used[m.Name]; !ok || digest != m.Digest {
			continue
		}
		b, err := o.request(ctx, "/api/generate", map[string]any{"model": m.Name, "keep_alive": 0, "stream": false}, 64<<10)
		var reply struct {
			Done   bool
			Reason string `json:"done_reason"`
		}
		if err != nil || json.Unmarshal(b, &reply) != nil || !reply.Done || reply.Reason != "unload" {
			return errOllamaRelease
		}
		delete(used, m.Name)
	}
	return nil
}

func findOllama() (string, error) {
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		for _, p := range []string{"/opt/homebrew/bin/ollama", "/usr/local/bin/ollama", "/Applications/Ollama.app/Contents/Resources/ollama"} {
			if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
				return p, nil
			}
		}
	}
	return "", errors.New("ollama_not_installed")
}
func startOwnedOllama() (*ollamaProcess, error) {
	if _, err := findOllama(); err != nil {
		return nil, err
	}
	host, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(host, "-owned-ollama")
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		pipe.Close()
		return nil, err
	}
	c := &ollamaProcess{control: pipe, done: make(chan struct{})}
	go func() { cmd.Wait(); pipe.Close(); close(c.done) }()
	return c, nil
}

// The supervisor has no profile or UI. EOF on the private inherited pipe
// also arrives when the Go app is killed; Ollama gets its normal shutdown.
func superviseOllama() error {
	info, err := os.Stdin.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		return errOllamaService
	}
	exe, err := findOllama()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "serve")
	cmd.Env = append(os.Environ(), "OLLAMA_HOST=127.0.0.1:11434", "OLLAMA_NO_CLOUD=1", "OLLAMA_NOPRUNE=1", "OLLAMA_DEBUG=0")
	if err = cmd.Start(); err != nil {
		return errOllamaService
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	eof := make(chan struct{})
	go func() { io.Copy(io.Discard, os.Stdin); close(eof) }()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	select {
	case <-signals:
	case err = <-exited:
		return err
	case <-eof:
	}
	cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-exited:
		return nil
	case <-time.After(4 * time.Second):
		cmd.Process.Kill()
		<-exited
		return nil
	}
}

type ollamaPreferences struct {
	Provider string
	Active   bool
	Enabled  bool
	Model    string
}

func readOllamaPreferences(r settingsReader) (p ollamaPreferences, err error) {
	provider, err := savedProvider(r)
	if err != nil {
		return p, err
	}
	p.Provider = provider
	p.Active = provider == "ollama"
	key := "v3_ollama_model"
	if p.Active {
		key = "ai_model"
	}
	if err = readSetting(r, key, &p.Model); err != nil {
		return p, err
	}
	err = readSetting(r, "enable_ai_optimization", &p.Enabled)
	return p, err
}

func (s *store) selectLocalModel(ctx context.Context, name string, enable bool) error {
	expected, err := s.ollamaPreferences()
	if err != nil {
		return err
	}
	l, err := s.ollama.acquire(ctx, 20*time.Second)
	if err != nil {
		return err
	}
	defer s.ollama.finish(l)
	m, err := s.ollama.selected(l, name)
	if err != nil {
		return ollamaIssue(l, err)
	}
	tx, err := s.BeginTx(l, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, err := readOllamaPreferences(tx)
	if err != nil {
		return err
	}
	if current != expected {
		return errors.New("provider_changed")
	}
	for k, v := range map[string]string{"ai_provider": "ollama", "ai_model": m.Name, "v3_ollama_model": m.Name} {
		if err = writeSetting(tx, k, v); err != nil {
			return err
		}
	}
	if enable {
		if err = writeSetting(tx, "enable_ai_optimization", true); err != nil {
			return err
		}
	}
	return tx.Commit()
}
func (s *store) ollamaPreferences() (ollamaPreferences, error) {
	tx, err := s.Begin()
	if err != nil {
		return ollamaPreferences{}, err
	}
	defer tx.Rollback()
	return readOllamaPreferences(tx)
}
func (s *store) disableLocalPolish() error {
	tx, err := s.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	p, err := savedProvider(tx)
	if err != nil {
		return err
	}
	if p == "ollama" {
		if err = writeSetting(tx, "enable_ai_optimization", false); err != nil {
			return err
		}
	}
	return tx.Commit()
}
