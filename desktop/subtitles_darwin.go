package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

type subtitleDocument struct {
	text   string
	cues   int
	source os.FileInfo
}

func subtitleTime(ms int64) string {
	return fmt.Sprintf("%02d:%02d:%02d,%03d", ms/3600000, ms/60000%60, ms/1000%60, ms%1000)
}

// Use completed Speech passages on the decoded media time axis. A textual
// revision has already replaced its entire overlapping passage in appleEngine.
func renderSubtitles(ctx context.Context, parts []passage, frames, origin int64, rate int, convert func(string) (string, error)) (subtitleDocument, error) {
	if rate < 8000 || rate > 96000 || origin < 0 || frames < 0 {
		return subtitleDocument{}, errors.New("subtitle_timing")
	}
	offset := float64(origin) / float64(rate)
	var out strings.Builder
	var last int64
	n := 0
	for _, p := range parts {
		if err := ctx.Err(); err != nil {
			return subtitleDocument{}, err
		}
		text := strings.TrimSpace(p.Text)
		if text == "" {
			continue
		}
		if math.IsNaN(p.Start) || math.IsNaN(p.End) || math.IsInf(p.Start, 0) || math.IsInf(p.End, 0) || p.Start < 0 || p.End <= p.Start || p.End > float64(frames)/float64(rate)+0.0005 {
			return subtitleDocument{}, errors.New("subtitle_timing")
		}
		start, end := int64(math.Round((p.Start+offset)*1000)), int64(math.Round((p.End+offset)*1000))
		if start < last || end <= start {
			return subtitleDocument{}, errors.New("subtitle_timing")
		}
		text, err := convert(text)
		if err != nil {
			return subtitleDocument{}, err
		}
		text = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"))
		for _, line := range strings.Split(text, "\n") {
			if strings.TrimSpace(line) == "" || strings.ContainsRune(line, 0) {
				return subtitleDocument{}, errors.New("subtitle_invalid_text")
			}
		}
		n++
		if n > 1 {
			out.WriteByte('\n')
		}
		fmt.Fprintf(&out, "%d\n%s --> %s\n%s\n", n, subtitleTime(start), subtitleTime(end), text)
		last = end
	}
	if n == 0 {
		return subtitleDocument{}, errors.New("no_speech")
	}
	return subtitleDocument{text: out.String(), cues: n}, nil
}

// Stream the selected descriptor through one local decoder and one Apple
// recognizer. Never spool subtitle input into recording recovery or history.
func (s *store) subtitleFile(ctx context.Context, resources, path string) (subtitleDocument, error) {
	var empty subtitleDocument
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return empty, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return empty, err
	}
	if !info.Mode().IsRegular() {
		return empty, errors.New("subtitle_source")
	}
	o, err := s.recognitionOptions()
	if err != nil {
		return empty, err
	}
	o.fileInput = true
	pcm, err := startMediaDecoder(ctx, resources, file, strings.TrimPrefix(filepath.Ext(path), "."))
	if err != nil {
		return empty, err
	}
	defer pcm.close()
	var header [16]byte
	if _, err = pcm.Read(header[:]); err != nil {
		if err == io.EOF {
			return empty, errors.New("audio_conversion_failed")
		}
		return empty, err
	}
	origin := int64(binary.LittleEndian.Uint64(header[8:]))
	rate := int(binary.LittleEndian.Uint32(header[4:8]))
	if string(header[:4]) != "SSP1" || rate < 8000 || rate > 96000 || origin < 0 || origin > int64(maxPCM)*int64(rate)/32000 {
		return empty, errors.New("audio_format")
	}
	a, err := startAppleAtRate(ctx, filepath.Join(resources, "apple-speech"), uid(), o.profile, rate)
	if err != nil {
		return empty, err
	}
	defer a.close()
	buf := make([]byte, 2*(rate/10))
	var total int64
	for {
		n, readErr := pcm.Read(buf)
		if n > 0 {
			if n%2 != 0 {
				return empty, errors.New("audio_format")
			}
			total += int64(n)
			if total > int64(maxPCM)*int64(rate)/16000 {
				return empty, errors.New("audio_too_long")
			}
			if err = a.feed(buf[:n]); err != nil {
				return empty, err
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return empty, readErr
		}
	}
	if _, err = a.call("finish", nil); err != nil {
		return empty, err
	}
	a.close()
	if err = o.startTextConverter(ctx, resources); err != nil {
		return empty, err
	}
	defer o.converter.close()
	doc, err := renderSubtitles(ctx, a.parts, total/2, origin, rate, func(text string) (string, error) { return s.finalizeASR(resources, text, o) })
	if err != nil {
		return empty, err
	}
	doc.source = pcm.before
	return doc, nil
}

// Publish a complete UTF-8 file. Replacing an existing regular file requires
// a separate confirmation tied to the observed identity, size and modification.
func (d subtitleDocument) save(path string, confirmed os.FileInfo) error {
	if d.cues <= 0 || d.text == "" || !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), ".srt") {
		return errors.New("subtitle_destination")
	}
	err := publishExportFile(context.Background(), path, ".speakslow-srt-", d.source, confirmed, func(f *os.File) error {
		_, err := io.WriteString(f, d.text)
		return err
	})
	switch {
	case errors.Is(err, errExportChanged):
		return errors.New("subtitle_destination_changed")
	case errors.Is(err, errExportTarget):
		return errors.New("subtitle_destination")
	default:
		return err
	}
}
