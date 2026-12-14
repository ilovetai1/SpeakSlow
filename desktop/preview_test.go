package main

import (
	"bufio"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func previewEvent(t *testing.T, engine *appleEngine, payload string) error {
	t.Helper()
	var m speechMessage
	if err := json.Unmarshal([]byte(payload), &m); err != nil {
		return err
	}
	return engine.update(m)
}
func TestPreviewRangeAndRefreshContract(t *testing.T) {
	a := appleEngine{id: "job"}
	var shown []string
	a.preview = func(text string) { shown = append(shown, text) }
	base := time.Unix(1, 0)
	for i, payload := range []string{
		`{"sessionId":"job","start":0,"end":4,"text":"初稿","finalizedThrough":0}`,
		`{"sessionId":"job","start":1,"end":2,"text":"繁中","finalizedThrough":2}`,
		`{"sessionId":"job","start":2,"end":3,"text":"Go","finalizedThrough":2}`,
		`{"sessionId":"job","start":3,"end":4,"text":"API","finalizedThrough":2}`,
		`{"sessionId":"job","start":2,"end":4,"text":"Go SDK","finalizedThrough":4}`,
	} {
		mustOK(t, previewEvent(t, &a, payload))
		a.publishPreview(base.Add(time.Duration(i) * 10 * time.Millisecond))
	}
	if len(shown) != 1 || shown[0] != "初稿" {
		t.Fatal("queued every transient revision")
	}
	a.publishPreview(base.Add(101 * time.Millisecond))
	if len(shown) != 2 || shown[1] != "繁中Go SDK" || a.transcript() != shown[1] {
		t.Fatal("latest revised text missing")
	}
	a.publishPreview(base.Add(time.Second))
	if len(shown) != 2 {
		t.Fatal("unchanged snapshot published")
	}
	for _, bad := range []string{
		`{"sessionId":"job","start":0,"end":2,"text":"污染","finalizedThrough":4}`,
		`{"sessionId":"job","start":4,"end":3,"text":"bad","finalizedThrough":4}`,
		`{"sessionId":"job","end":3,"text":"bad","finalizedThrough":4}`,
		`{"sessionId":"job","start":2,"end":null,"text":"bad","finalizedThrough":4}`,
		`{"sessionId":"job","start":2,"end":3,"finalizedThrough":4}`,
		`{"sessionId":"job","start":4,"end":5,"text":"bad"}`,
	} {
		if previewEvent(t, &a, bad) == nil || a.transcript() != shown[1] {
			t.Fatal("invalid event changed the recognized text")
		}
	}
}

func TestPreviewKeepsUnchangedPassagesAndASCIIBoundaries(t *testing.T) {
	a := appleEngine{id: "job"}
	for _, line := range []string{
		`{"sessionId":"job","start":2,"end":3,"text":"SDK","finalizedThrough":0}`,
		`{"sessionId":"job","start":0,"end":1,"text":"Go","finalizedThrough":0}`,
		`{"sessionId":"job","start":1,"end":2,"text":"works","finalizedThrough":0}`,
		`{"sessionId":"job","start":3,"end":4,"text":"版本","finalizedThrough":0}`,
	} {
		mustOK(t, previewEvent(t, &a, line))
	}
	if a.transcript() != "Go works SDK版本" {
		t.Fatal("out-of-order passages or separators changed")
	}
	mustOK(t, previewEvent(t, &a, `{"sessionId":"job","start":0.5,"end":2.5,"text":"","finalizedThrough":0}`))
	if a.transcript() != "版本" {
		t.Fatal("retracted passages still visible")
	}
}

func TestPreviewReplyOnlyUsesOwnedSession(t *testing.T) {
	lines := strings.Join([]string{
		`{"event":"result","sessionId":"previous","text":"上一筆","start":8,"end":9,"finalizedThrough":0}`,
		`{"event":"result","sessionId":"current","text":"這一筆","start":0,"end":2,"finalizedThrough":0}`,
		`{"id":"7","success":true}`,
	}, "\n")
	a := appleEngine{id: "current", lines: bufio.NewScanner(strings.NewReader(lines))}
	_, err := a.readReply("feed", "7")
	mustOK(t, err)
	if len(a.parts) != 1 || a.transcript() != "這一筆" {
		t.Fatal("another session altered the preview")
	}
	a.lines = bufio.NewScanner(strings.NewReader(`{"event":"result","text":"missing owner","start":0,"end":2,"finalizedThrough":0}`))
	if _, err = a.readReply("feed", "8"); err == nil || a.transcript() != "這一筆" {
		t.Fatal("ownerless result was accepted")
	}
}
