package main

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

//go:embed polish_prompt.txt
var polishInstruction string

type modelReply struct {
	ProtocolVersion, Generation int
	ID, Code                    string
	Success                     bool
	Result                      struct {
		Helper, Text, Locale, Variant                                                                          string
		MaximumMessageBytes, InputTokenCount, OutputTokenCount, MaxOutputTokens, FramingAllowance, ContextSize int
		Complete, Available                                                                                    bool
	}
}

// Each job owns the helper and its framework session. Only JSONL goes through
// the pipes. No transcript or prompt is passed via argv, environment or logs.
func applePolish(ctx context.Context, resources, instruction, text string) (string, error) {
	if len(text) > 131040 || len(instruction) > 131072 {
		return "", errors.New("polish_input_limit")
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(resources, "apple-foundation-models"))
	in, e := cmd.StdinPipe()
	if e != nil {
		return "", e
	}
	out, e := cmd.StdoutPipe()
	if e != nil {
		return "", e
	}
	if e = cmd.Start(); e != nil {
		return "", e
	}
	defer func() { in.Close(); cmd.Process.Kill(); cmd.Wait() }()
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 4096), 262144)
	request := func(op string, args map[string]any) (modelReply, error) {
		var r modelReply
		u := uid()
		id := u[:8] + "-" + u[8:12] + "-" + u[12:16] + "-" + u[16:20] + "-" + u[20:]
		args["id"] = id
		args["op"] = op
		args["protocolVersion"] = 1
		args["generation"] = 1
		b, e := json.Marshal(args)
		if e != nil || len(b) >= 262144 {
			return r, errors.New("polish_input_limit")
		}
		if _, e = in.Write(append(b, '\n')); e != nil || !scanner.Scan() {
			return r, polishTransportError(ctx, e, "polish_helper_failed")
		}
		if json.Unmarshal(scanner.Bytes(), &r) != nil || r.ID != id || r.Generation != 1 || r.ProtocolVersion != 1 {
			return r, errors.New("polish_unavailable")
		}
		if !r.Success {
			switch r.Code {
			case "timeout":
				return r, errPolishTimeout
			case "output_over_limit", "refusal", "guardrail_violation":
				return r, errPolishIncomplete
			default:
				return r, errors.New("polish_unavailable")
			}
		}
		return r, nil
	}
	hello, e := request("handshake", map[string]any{})
	if e != nil {
		return "", e
	}
	if hello.Result.Helper != "apple-foundation-models" || hello.Result.MaximumMessageBytes != 262144 {
		return "", errors.New("polish_handshake")
	}
	r, e := request("generate", map[string]any{"instructions": instruction, "prompt": "<transcript>\n" + text + "\n</transcript>", "locale": "zh-TW", "timeoutMs": 60000, "maxOutputTokens": 1024})
	if e != nil {
		return "", e
	}
	v := r.Result
	if !v.Available || !v.Complete || v.Locale != "zh-TW" || !(v.Variant == "core3" || v.Variant == "core_advanced3") || v.InputTokenCount <= 0 || v.OutputTokenCount <= 0 || v.OutputTokenCount >= 1024 || v.MaxOutputTokens != 1024 || v.FramingAllowance != 64 || v.InputTokenCount+1088 > v.ContextSize || strings.TrimSpace(v.Text) == "" || len(v.Text) > 131072 {
		return "", errPolishIncomplete
	}
	return polishedContent(v.Text)
}
