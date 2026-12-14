package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"io"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

type comparisonPass struct {
	Profile           string
	Text              string
	Issue             string
	PrepareMS         float64
	FirstTextMS       *float64
	AudioEndToFinalMS float64
	Frames            int64
	Rate, Channels    int
	pcmDigest         string
}
type appleComparison struct {
	Passes       []comparisonPass
	SourceSHA256 string
}

func milliseconds(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func comparePass(ctx context.Context, resources, profile string, f *os.File, check func() error) (r comparisonPass, err error) {
	r.Profile = profile
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return r, err
	}
	stream, err := nativeWAV(f)
	if err != nil {
		if errors.Is(err, errTruncatedWAV) {
			return r, err
		}
		reader, closeInput, err := convertedPCM(ctx, resources, f)
		if err != nil {
			return r, err
		}
		defer closeInput()
		stream = &waveStream{reader, 16000, 1}
	}
	a, err := launchApple(ctx, filepath.Join(resources, "apple-speech"), uid(), profile)
	if err != nil {
		return r, err
	}
	defer a.close()
	cap, err := a.call("probe", nil)
	if err != nil {
		return r, err
	}
	if cap.Result.State != "ready" {
		return r, errors.New("assets_not_ready")
	}
	a.timeResults()
	r.Rate, r.Channels = stream.rate, stream.channels
	prepareAt := time.Now()
	if err = a.start(stream.rate, stream.channels); err != nil {
		return r, err
	}
	inputAt := time.Now()
	r.PrepareMS = milliseconds(inputAt.Sub(prepareAt))
	audioEnd := inputAt
	nextCheck := inputAt.Add(time.Second)
	frameBytes := 2 * stream.channels
	buf := make([]byte, (stream.rate/10)*frameBytes)
	digest := sha256.New()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	for {
		if err = ctx.Err(); err != nil {
			return r, err
		}
		if now := time.Now(); !now.Before(nextCheck) {
			if err = check(); err != nil {
				return r, err
			}
			nextCheck = now.Add(time.Second)
		}
		n, readErr := stream.Read(buf)
		if n > 0 {
			if n%frameBytes != 0 {
				return r, errors.New("audio_format")
			}
			if r.Frames+int64(n/frameBytes) > maxPCM/2 {
				return r, errors.New("audio_too_long")
			}
			r.Frames += int64(n / frameBytes)
			audioEnd = inputAt.Add(time.Duration(r.Frames) * time.Second / time.Duration(stream.rate))
			if delay := time.Until(audioEnd); delay > 0 {
				timer.Reset(delay)
				select {
				case <-timer.C:
				case <-ctx.Done():
					return r, ctx.Err()
				}
			}
			digest.Write(buf[:n])
			if err = a.feed(buf[:n]); err != nil {
				return r, err
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return r, readErr
		}
	}
	r.Text, err = a.finish()
	if err != nil {
		return r, err
	}
	r.AudioEndToFinalMS = milliseconds(max(time.Since(audioEnd), 0))
	if !a.firstText.IsZero() {
		x := milliseconds(max(a.firstText.Sub(inputAt), 0))
		r.FirstTextMS = &x
	}
	r.pcmDigest = hex.EncodeToString(digest.Sum(nil))
	return r, nil
}

func hashComparisonSource(ctx context.Context, f *os.File, size int64) (string, error) {
	h := sha256.New()
	n, err := io.Copy(h, importReader{ctx, io.NewSectionReader(f, 0, size)})
	if err != nil {
		return "", err
	}
	if n != size {
		return "", errHistoryChanged
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Reopen only for identity checks. Both passes actually consume the same
// already-open regular recording. No full WAV or transcript goes into SQLite.
func (s *store) compareHistory(ctx context.Context, resources string, id int64, speech string, dictationFirst bool, progress func(int, string)) (appleComparison, error) {
	var result appleComparison
	if speech != "accurate" && speech != "responsive" {
		return result, errors.New("invalid_speech_profile")
	}
	var selected string
	if err := s.QueryRowContext(ctx, "SELECT audio_path FROM transcriptions WHERE id=? AND audio_path IS NOT NULL AND audio_path<>''", id).Scan(&selected); err != nil {
		return result, err
	}
	f, err := s.openRecording(selected)
	if err != nil {
		return result, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return result, err
	}
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var path string
		if err := s.QueryRowContext(ctx, "SELECT coalesce(audio_path,'') FROM transcriptions WHERE id=?", id).Scan(&path); err != nil {
			return err
		}
		if path != selected {
			return errHistoryChanged
		}
		named, err := s.openRecording(path)
		if err != nil {
			return err
		}
		defer named.Close()
		info, err := named.Stat()
		if err != nil {
			return err
		}
		if !os.SameFile(before, info) || before.Size() != info.Size() || !before.ModTime().Equal(info.ModTime()) {
			return errHistoryChanged
		}
		return nil
	}
	hash, err := hashComparisonSource(ctx, f, before.Size())
	if err != nil {
		return result, err
	}
	profiles := []string{speech, "dictation"}
	if dictationFirst {
		profiles[0], profiles[1] = profiles[1], profiles[0]
	}
	for i, profile := range profiles {
		if err = check(); err != nil {
			return appleComparison{}, err
		}
		progress(i, profile)
		row, e := comparePass(ctx, resources, profile, f, check)
		if errors.Is(e, errHistoryChanged) {
			return appleComparison{}, e
		}
		if err = check(); err != nil {
			return appleComparison{}, err
		}
		if e != nil {
			row = comparisonPass{Profile: profile, Issue: historyRetryMessage(e)}
		}
		result.Passes = append(result.Passes, row)
	}
	after, err := hashComparisonSource(ctx, f, before.Size())
	if err != nil {
		return appleComparison{}, err
	}
	if after != hash || result.Passes[0].Issue == "" && result.Passes[1].Issue == "" && result.Passes[0].pcmDigest != result.Passes[1].pcmDigest {
		return appleComparison{}, errHistoryChanged
	}
	if err = check(); err != nil {
		return appleComparison{}, err
	}
	result.SourceSHA256 = hash
	return result, nil
}

func comparisonScore(reference, hypothesis string) string {
	clean := func(s string) []rune {
		reader := bufio.NewReader(transform.NewReader(strings.NewReader(s), transform.Chain(norm.NFKC, cases.Lower(language.Und))))
		var chars []rune
		for len(chars) <= 2000 {
			r, _, err := reader.ReadRune()
			if err != nil {
				break
			}
			if !unicode.IsPunct(r) && !unicode.Is(unicode.Z, r) && !(r >= '\t' && r <= '\r') && r != '\ufeff' {
				chars = append(chars, r)
			}
		}
		return chars
	}
	a := clean(reference)
	if len(a) == 0 {
		return "未填參考文字"
	}
	b := clean(hypothesis)
	if len(a) > 2000 || len(b) > 2000 {
		return "每份文字的計分上限為 2000 字"
	}
	prev, next := make([]int, len(b)+1), make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i, r := range a {
		next[0] = i + 1
		for j, v := range b {
			cost := 0
			if r != v {
				cost = 1
			}
			next[j+1] = min(next[j]+1, prev[j+1]+1, prev[j]+cost)
		}
		prev, next = next, prev
	}
	edits, characters := prev[len(b)], len(a)
	// Match the v2 display's (rate * 100).toFixed(2): round the actual
	// binary64 value, with an exact halfway case rounded upward.
	percentage := new(big.Rat).SetFloat64((float64(edits) / float64(characters)) * 100)
	scaled := new(big.Int).Mul(percentage.Num(), big.NewInt(100))
	cents, remainder := new(big.Int), new(big.Int)
	cents.QuoRem(scaled, percentage.Denom(), remainder)
	if remainder.Lsh(remainder, 1).Cmp(percentage.Denom()) >= 0 {
		cents.Add(cents, big.NewInt(1))
	}
	value := cents.Int64()
	return fmt.Sprintf("%d.%02d%%（%d／%d）", value/100, value%100, edits, characters)
}
