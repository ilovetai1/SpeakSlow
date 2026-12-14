package main

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSubtitleNativeRangesAndText(t *testing.T) {
	parts := []passage{{0, 0, ""}, {0.1255, 1.25, " 原文 "}, {64.5, 65, "第二段"}}
	doc, err := renderSubtitles(context.Background(), parts, 65*16000, 0, 16000, func(in string) (string, error) { return strings.ReplaceAll(in, "原文", "繁中"), nil })
	mustOK(t, err)
	want := "1\n00:00:00,126 --> 00:00:01,250\n繁中\n\n2\n00:01:04,500 --> 00:01:05,000\n第二段\n"
	if doc.text != want || doc.cues != 2 || subtitleTime(3600000) != "01:00:00,000" {
		t.Fatal("wrong numbering, text or timeline")
	}
	pass := func(s string) (string, error) { return s, nil }
	for _, bad := range [][]passage{
		{{0, 0, "字"}}, {{1.0001, 1.0002, "字"}}, {{2, 4, "甲"}, {3, 5, "乙"}},
		{{-1, 2, "字"}}, {{0, 70, "字"}}, {{0, math.NaN(), "字"}}, {{0, math.Inf(1), "字"}},
		{{0, 1, "甲\n\n乙"}}, {{0, 1, "甲\x00乙"}},
	} {
		result, e := renderSubtitles(context.Background(), bad, 65*16000, 0, 16000, pass)
		if e == nil || result.text != "" {
			t.Fatal("bad cue accepted or partial result leaked")
		}
	}
	if _, e := renderSubtitles(context.Background(), parts, 65*16000, 0, 16000, func(string) (string, error) { return " ", nil }); e == nil {
		t.Fatal("conversion removed a cue silently")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := renderSubtitles(ctx, parts, 65*16000, 0, 16000, pass); !errors.Is(e, context.Canceled) {
		t.Fatal("cancelled export accepted")
	}
}
func TestSubtitlePublishAndReplace(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.wav")
	mustOK(t, os.WriteFile(source, []byte("fixture"), 0600))
	info, err := os.Stat(source)
	mustOK(t, err)
	doc := subtitleDocument{text: "fixture subtitle", cues: 1, source: info}
	out := filepath.Join(dir, "file.srt")
	mustOK(t, doc.save(out, nil))
	if !errors.Is(doc.save(out, nil), os.ErrExist) {
		t.Fatal("replaced without confirmation")
	}
	old, err := os.Stat(out)
	mustOK(t, err)
	mustOK(t, os.WriteFile(out, []byte("another edit"), 0600))
	if doc.save(out, old) == nil {
		t.Fatal("replaced changed destination")
	}
	data, err := os.ReadFile(out)
	mustOK(t, err)
	if string(data) != "another edit" {
		t.Fatal("lost intervening edit")
	}
	approved, err := os.Stat(out)
	mustOK(t, err)
	mustOK(t, doc.save(out, approved))
	data, err = os.ReadFile(out)
	mustOK(t, err)
	if string(data) != doc.text {
		t.Fatal("wrong file contents")
	}
	alias := filepath.Join(dir, "alias.srt")
	mustOK(t, os.Link(source, alias))
	if doc.save(alias, info) == nil {
		t.Fatal("overwrote media through hard link")
	}
	link := filepath.Join(dir, "link.srt")
	mustOK(t, os.Symlink(source, link))
	if doc.save(link, nil) == nil {
		t.Fatal("followed output symlink")
	}
}

func TestSubtitleConcurrentConfirmAndSilence(t *testing.T) {
	if _, e := renderSubtitles(context.Background(), []passage{{0, 1, "  "}}, 16000, 0, 16000, func(s string) (string, error) { return s, nil }); e == nil || e.Error() != "no_speech" {
		t.Fatal("empty speech reported success")
	}
	out := filepath.Join(t.TempDir(), "result.srt")
	mustOK(t, os.WriteFile(out, []byte("original"), 0600))
	approved, e := os.Stat(out)
	mustOK(t, e)
	start := make(chan struct{})
	done := make(chan error, 2)
	for _, value := range []string{"first", "second"} {
		go func(text string) { <-start; done <- (subtitleDocument{cues: 1, text: text}).save(out, approved) }(value)
	}
	close(start)
	winners := 0
	for i := 0; i < 2; i++ {
		if <-done == nil {
			winners++
		}
	}
	if winners != 1 {
		t.Fatal("more or fewer than one confirmed replacement")
	}
}

func TestDiskFullSubtitleKeepsReviewedFile(t *testing.T) {
	root, e := os.MkdirTemp(smallTestVolume(t), "srt-")
	mustOK(t, e)
	defer os.RemoveAll(root)
	out := filepath.Join(root, "existing.srt")
	mustOK(t, os.WriteFile(out, []byte("prior subtitle"), 0600))
	approved, e := os.Stat(out)
	mustOK(t, e)
	oversized := subtitleDocument{cues: 1, text: strings.Repeat("x", 40<<20)}
	if err := oversized.save(out, approved); !errors.Is(err, syscall.ENOSPC) {
		t.Fatal("expected actual disk-full failure")
	}
	content, e := os.ReadFile(out)
	mustOK(t, e)
	files, e := os.ReadDir(root)
	mustOK(t, e)
	if string(content) != "prior subtitle" || len(files) != 1 {
		t.Fatal("failed save left partial data")
	}
	t.Log("subtitle_disk_full_errno=ENOSPC existing_file_preserved=true partial_files=0")
}

// Synthetic codec coverage for CI without a microphone, assets or a UI session.
func TestPackagedSubtitleDecoder(t *testing.T) {
	res := os.Getenv("SPEAKSLOW_TEST_MEDIA_RESOURCES")
	if res == "" {
		res = os.Getenv("SPEAKSLOW_TEST_APP_RESOURCES")
	}
	if res == "" {
		t.Skip("requires the packaged local media decoder")
	}
	const frames = 44101
	data := make([]byte, frames*4)
	le.PutUint16(data[:2], 12000)
	le.PutUint16(data[2:4], 4000)
	last := data[len(data)-4:]
	left, right := int16(-9000), int16(-3000)
	le.PutUint16(last[:2], uint16(left))
	le.PutUint16(last[2:], uint16(right))
	h := header(int64(len(data)))
	le.PutUint16(h[22:24], 2)
	le.PutUint32(h[24:28], 44100)
	le.PutUint32(h[28:32], 44100*4)
	le.PutUint16(h[32:34], 4)
	path := filepath.Join(t.TempDir(), "stereo.wav")
	mustOK(t, os.WriteFile(path, append(h, data...), 0600))
	f, err := os.Open(path)
	mustOK(t, err)
	defer f.Close()
	cmd := exec.Command(filepath.Join(res, "media-pcm"), "wav")
	cmd.ExtraFiles = []*os.File{f}
	got, err := cmd.Output()
	mustOK(t, err)
	if len(got) != 16+frames*2 || string(got[:4]) != "SSP1" || le.Uint32(got[4:8]) != 44100 || le.Uint64(got[8:16]) != 0 ||
		int16(le.Uint16(got[16:18])) != 8000 || int16(le.Uint16(got[len(got)-2:])) != -6000 ||
		bytes.Count(got[18:len(got)-2], []byte{0}) != 2*(frames-2) {
		t.Fatal("native decoder did not preserve the exact stereo frame range")
	}
}
