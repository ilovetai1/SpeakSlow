package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
)

type passage struct {
	Start, End float64
	Text       string
}
type speechMessage struct {
	ID, Event, SessionID, Error  string
	Success                      bool
	Start, End, FinalizedThrough *float64
	Text                         *string
	Result                       struct {
		Protocol      int
		State, Reason string
	}
}
type appleEngine struct {
	cmd                  *exec.Cmd
	input                io.WriteCloser
	lines                *bufio.Scanner
	id, profile          string
	seq, request         int
	rate, channels       int
	parts                []passage
	watermark, latestEnd float64
	preview              func(string)
	previewChanged       bool
	lastPreview          time.Time
	timedLines           chan timedAppleLine
	stopReader           chan struct{}
	firstText            time.Time
}

func launchApple(ctx context.Context, helper, id, profile string) (*appleEngine, error) {
	if profile != "accurate" && profile != "responsive" && profile != "dictation" {
		return nil, errors.New("invalid_speech_profile")
	}
	cmd := exec.CommandContext(ctx, helper)
	in, e := cmd.StdinPipe()
	if e != nil {
		return nil, e
	}
	out, e := cmd.StdoutPipe()
	if e != nil {
		return nil, e
	}
	if e = cmd.Start(); e != nil {
		return nil, e
	}
	a := &appleEngine{cmd: cmd, input: in, lines: bufio.NewScanner(out), id: id, profile: profile}
	a.lines.Buffer(make([]byte, 4096), 262144)
	r, e := a.call("hello", nil)
	if e == nil && r.Result.Protocol != 2 {
		e = errors.New("speech_protocol_version")
	}

	if e != nil {
		a.close()
		return nil, e
	}
	return a, nil
}
func startApple(ctx context.Context, helper, id, profile string) (*appleEngine, error) {
	return startAppleAtRate(ctx, helper, id, profile, 16000)
}
func startAppleAtRate(ctx context.Context, helper, id, profile string, rate int) (*appleEngine, error) {
	if rate < 8000 || rate > 96000 {
		return nil, errors.New("audio_format")
	}
	a, e := launchApple(ctx, helper, id, profile)
	if e != nil {
		return nil, e
	}
	if e = a.start(rate, 1); e != nil {
		a.close()
		return nil, e
	}
	return a, nil
}

func (a *appleEngine) start(rate, channels int) error {
	if rate < 8000 || rate > 96000 || (channels != 1 && channels != 2) {
		return errors.New("audio_format")
	}
	a.rate, a.channels = rate, channels
	_, err := a.call("start", map[string]any{"sampleRate": rate, "channelCount": channels})
	return err
}

func (a *appleEngine) close() {
	if a.cmd.ProcessState != nil {
		return
	}
	if a.stopReader != nil {
		close(a.stopReader)
	}
	a.input.Close()
	a.cmd.Process.Kill()
	a.cmd.Wait()
	if a.timedLines != nil {
		for range a.timedLines {
		}
	}
}
func (a *appleEngine) update(r speechMessage) error {
	if r.SessionID != a.id || r.Start == nil || r.End == nil || r.FinalizedThrough == nil || r.Text == nil || *r.Start < 0 || *r.End < *r.Start {
		return errors.New("speech_result_range")
	}
	p := passage{*r.Start, *r.End, *r.Text}
	if p.Start >= a.latestEnd {
		a.parts = append(a.parts, p)
	} else {
		overlaps := func(old passage) bool { return old.Start < p.End && old.End > p.Start }
		if p.Start < a.watermark-0.001 && slices.ContainsFunc(a.parts, overlaps) {
			return errors.New("speech_result_after_final")
		}
		a.parts = slices.DeleteFunc(a.parts, overlaps)
		at := sort.Search(len(a.parts), func(i int) bool { return a.parts[i].Start > p.Start })
		a.parts = slices.Insert(a.parts, at, p)
	}
	a.latestEnd = max(a.latestEnd, p.End)
	a.watermark = max(a.watermark, *r.FinalizedThrough)
	a.previewChanged = true
	return nil
}

func (a *appleEngine) call(op string, fields map[string]any) (r speechMessage, err error) {
	if fields == nil {
		fields = map[string]any{}
	}
	a.request++
	id := fmt.Sprint(a.request)
	fields["id"] = id
	fields["op"] = op
	fields["sessionId"] = a.id
	fields["profile"] = a.profile
	timeout := 30 * time.Second
	if op == "install" {
		timeout = 10 * time.Minute
	}
	if op == "finish" {
		timeout = 2 * time.Minute
	}
	expired := make(chan struct{})
	timer := time.AfterFunc(timeout, func() { a.cmd.Process.Kill(); close(expired) })
	defer func() {
		if !timer.Stop() {
			<-expired // Complete the kill before releasing this request's helper.
			err = errors.New("speech_helper_timeout")
		}
	}()
	if e := json.NewEncoder(a.input).Encode(fields); e != nil {
		return r, errors.New("speech_helper_write")
	}
	return a.readReply(op, id)
}

type timedAppleLine struct {
	data []byte
	at   time.Time
}

// During real-time replay results may arrive between feed requests. Stamp
// stdout on receipt instead of charging the next pacing delay to first text.
func (a *appleEngine) timeResults() {
	a.timedLines = make(chan timedAppleLine, 8)
	a.stopReader = make(chan struct{})
	go func() {
		defer close(a.timedLines)
		for a.lines.Scan() {
			line := timedAppleLine{at: time.Now(), data: append([]byte(nil), a.lines.Bytes()...)}
			select {
			case a.timedLines <- line:
			case <-a.stopReader:
				return
			}
		}
	}()
}

func (a *appleEngine) nextLine() (timedAppleLine, bool) {
	if a.timedLines != nil {
		line, ok := <-a.timedLines
		return line, ok
	}
	if a.lines.Scan() {
		return timedAppleLine{data: a.lines.Bytes()}, true
	}
	return timedAppleLine{}, false
}
func (a *appleEngine) readReply(op, id string) (r speechMessage, err error) {
	for {
		line, ok := a.nextLine()
		if !ok {
			break
		}
		r = speechMessage{}
		if e := json.Unmarshal(line.data, &r); e != nil {
			return r, errors.New("speech_protocol")
		}
		if op == "install" && r.Event == "download" {
			continue
		}
		if r.Event == "result" {
			if r.SessionID != "" && r.SessionID != a.id {
				continue
			}
			if e := a.update(r); e != nil {
				return r, e
			}
			if !line.at.IsZero() && a.firstText.IsZero() && strings.TrimSpace(*r.Text) != "" {
				a.firstText = line.at
			}
			continue
		}
		if r.ID != id {
			return r, errors.New("speech_response_id")
		}
		if !r.Success {
			switch r.Error {
			case "assets_not_ready", "locale_unsupported", "device_unsupported", "audio_backpressure", "audio_format":
				return r, errors.New(r.Error)
			}
			return r, errors.New("speech_analysis_failed")
		}
		return r, nil
	}
	if a.lines.Err() != nil {
		return r, errors.New("speech_protocol")
	}
	return r, errors.New("speech_helper_exited")
}
func (a *appleEngine) feed(b []byte) error {
	if a.channels <= 0 || len(b)%(2*a.channels) != 0 {
		return errors.New("audio_format")
	}
	_, e := a.call("feed", map[string]any{"frames": len(b) / (2 * a.channels), "sequence": a.seq, "channelCount": a.channels, "sampleRate": a.rate, "pcm": b})
	a.seq++
	// Build at most one full preview per refresh interval. Later feed ACKs
	// publish pending revisions even when speech pauses between results.
	if e == nil {
		a.publishPreview(time.Now())
	}
	return e
}
func (a *appleEngine) publishPreview(now time.Time) {
	if a.preview != nil && a.previewChanged && now.Sub(a.lastPreview) >= 100*time.Millisecond {
		a.lastPreview = now
		a.previewChanged = false
		a.preview(a.transcript())
	}
}
func asciiWord(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}
func (a *appleEngine) finish() (string, error) {
	if _, e := a.call("finish", nil); e != nil {
		return "", e
	}
	return a.transcript(), nil
}
func (a *appleEngine) transcript() string { return a.joinPassages(false) }
func (a *appleEngine) joinPassages(breaks bool) string {
	var previousEnd float64
	var out strings.Builder
	var last byte
	for _, p := range a.parts {
		if len(p.Text) == 0 {
			continue
		}
		if breaks && out.Len() > 0 && p.Start-previousEnd >= 1.1 {
			out.WriteByte('\n')
		} else if asciiWord(last) && asciiWord(p.Text[0]) {
			out.WriteByte(' ')
		}
		out.WriteString(p.Text)
		previousEnd = p.End
		last = p.Text[len(p.Text)-1]
	}
	return strings.TrimSpace(out.String())
}

// One owned recognizer per job. Process death or cancellation cannot deliver
// a result to a later job. Windows/Linux use the bundled Sherpa JSONL worker.
func recognizeSherpa(ctx context.Context, resources, path string) (recognition, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	name := "sherpa_server"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	cmd := exec.CommandContext(ctx, filepath.Join(resources, name))
	hideHelper(cmd)
	cmd.Dir = resources
	cmd.Env = append(os.Environ(), "SPEAKSLOW_GO_CANDIDATE=1", "ELECTRON_USER_DATA="+filepath.Dir(filepath.Dir(path)))
	in, e := cmd.StdinPipe()
	if e != nil {
		return recognition{}, e
	}
	out, e := cmd.StdoutPipe()
	if e != nil {
		return recognition{}, e
	}
	if e = cmd.Start(); e != nil {
		return recognition{}, e
	}
	defer func() { in.Close(); cmd.Process.Kill(); cmd.Wait() }()
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	read := func() (recognition, error) {
		var r struct {
			Success bool
			Text    string
			Raw     string `json:"raw_text"`
		}
		if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &r) != nil || !r.Success {
			return recognition{}, errors.New("sherpa_failed")
		}
		return recognition{r.Raw, r.Text}, nil
	}
	if _, e = read(); e != nil {
		return recognition{}, e
	}
	if e = json.NewEncoder(in).Encode(map[string]any{"action": "transcribe", "audio_path": path}); e != nil {
		return recognition{}, errors.New("sherpa_protocol")
	}
	return read()
}
