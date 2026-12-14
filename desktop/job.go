package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

type options struct {
	stoppedBundle                  func() string
	words                          vocabulary
	converter                      *textConverter
	language                       string
	convertTraditional, fileInput  bool
	autoLineBreak, autoFormatLists bool
	profile                        string
	outputSettings
	save                              bool
	mic                               string
	legacyMic                         bool
	polish                            bool
	provider, outputMode, instruction string
	preview                           func(string)
	present                           func(string)        // publish the current result in the desktop panel
	baseline                          func(string) string // live dispatch returns an empty string on success or when output is disabled
}

func (s *store) recognitionOptions() (options, error) {
	o := options{language: "zh-TW", convertTraditional: true, profile: "dictation"}
	for k, v := range map[string]any{"language": &o.language, "convert_transcription": &o.convertTraditional, "apple_response_profile": &o.profile} {
		if err := s.setting(k, v); err != nil {
			return o, err
		}
	}
	return o, nil
}

func (s *store) options() (options, error) {
	o, err := s.recognitionOptions()
	if err != nil {
		return o, err
	}
	o.save = true
	o.outputMode = "fast"
	o.instruction = polishInstruction
	for k, v := range map[string]any{"auto_line_break": &o.autoLineBreak, "auto_format_lists": &o.autoFormatLists, "save_audio": &o.save, "enable_ai_optimization": &o.polish, "apple_polishing_output_mode": &o.outputMode, "transcript_polishing_prompt": &o.instruction} {
		if err := s.setting(k, v); err != nil {
			return o, err
		}
	}
	o.outputSettings, err = s.outputSettings()
	if err != nil {
		return o, err
	}
	o.mic, o.legacyMic, err = s.microphonePreference()
	if err != nil {
		return o, err
	}
	provider, err := s.provider()
	o.provider = provider
	return o, err
}

// An explicit native default supersedes even an imported, opaque browser ID.
func (s *store) microphonePreference() (uid string, needsSelection bool, err error) {
	found, err := lookupSetting(s, "v3_microphone_uid", &uid)
	if err != nil || found || runtime.GOOS != "darwin" {
		return uid, false, err
	}
	var browserID string
	if err = s.setting("mic_device_id", &browserID); err != nil {
		return "", false, err
	}
	return "", browserID != "" && browserID != "default", nil
}

type recognition struct{ raw, text string }
type result struct {
	text            string
	fresh           bool
	bytes           int64
	eofToCommit     time.Duration
	baselineHandled bool
	issue           string
}

var errDiscard = errors.New("user_cancelled")
var errShutdown = errors.New("app_shutdown")
var errRecoverySync = errors.New("recording_recovery_write_failed")
var errDiscardCleanup = errors.New("discard_cleanup_failed")

// Source returns EOF only on an orderly stop. Cancellation while reading or
// finalizing suppresses delivery. Failures keep the on-disk spool for recovery.
func (s *store) run(ctx context.Context, resources, id string, o options, ready func(), source io.Reader) (res result, err error) {
	p, e := newSpool(s.root, id)
	if e != nil {
		return res, e
	}
	committed := false
	diskFailed := false
	defer func() {
		// The owner can still save queued, validated mic frames if recognition
		// or capture stopped. After a partial disk write only the continuous prefix
		// is safe to retain. A user discard must never drain this queue to disk.
		discard := errors.Is(context.Cause(ctx), errDiscard) || errors.Is(err, errDiscard)
		preserve := !committed && p.file != nil && !discard && (err != nil || ctx.Err() != nil)
		var drainErr, sealErr error
		if preserve {
			if mic, ok := source.(*pcmStream); ok && !diskFailed {
				drainErr = mic.drain(p.append)
			}
			sealErr = p.seal()
		}
		var closeErr error
		if !committed && discard {
			if e := p.discard(); e != nil && !errors.Is(e, os.ErrNotExist) {
				err = errors.Join(errDiscardCleanup, e)
			}
		} else {
			closeErr = p.close()
		}
		if preserve && (diskFailed || drainErr != nil || sealErr != nil || closeErr != nil) {
			err = errors.Join(errRecoverySync, err, drainErr, sealErr, closeErr)
			return
		}
		if err == nil {
			err = closeErr
		}
	}()
	var apple *appleEngine
	if runtime.GOOS == "darwin" {
		apple, e = startApple(ctx, filepath.Join(resources, "apple-speech"), id, o.profile)
		if e != nil {
			return res, e
		}
		apple.preview = o.preview
		if o.preview != nil {
			defer o.preview("")
		}
		defer apple.close()
	}
	ready()
	buf := make([]byte, 3200)
	for {
		if e = ctx.Err(); e != nil {
			return res, e
		}
		n, re := source.Read(buf)
		if n > 0 {
			if e = p.append(buf[:n]); e != nil {
				diskFailed = true
				return res, e
			}
			if apple != nil {
				if e = apple.feed(buf[:n]); e != nil {
					return res, e
				}
			}
		}
		if re == io.EOF {
			break
		}
		if re != nil {
			return res, re
		}
	}
	eof := time.Now()
	if p.bytes < 3200 {
		if e = p.discard(); e != nil {
			return res, e
		}
		return res, errors.New("audio_too_short")
	}
	if e = p.seal(); e != nil {
		return res, e
	}
	// Warm the phrase dictionaries while Speech drains. A live microphone does
	// not need the converter's heap for the entire recording.
	if e = o.startTextConverter(ctx, resources); e != nil {
		return res, e
	}
	defer o.converter.close()
	var recognized recognition
	if apple != nil {
		recognized.text, e = apple.finish()
		apple.close()
		recognized.raw = recognized.text
		if o.autoLineBreak && !o.fileInput {
			recognized.text = apple.joinPassages(true)
		}
	} else {
		recognized, e = recognizeSherpa(ctx, resources, p.path)
	}
	if e != nil {
		return res, e
	}
	if strings.TrimSpace(recognized.text) == "" {
		if e = p.discard(); e != nil {
			return res, e
		}
		return res, errors.New("no_speech")
	}
	if o.stoppedBundle != nil && !o.fileInput {
		o.words, e = s.vocabulary(ctx, o.stoppedBundle())
		if e != nil {
			return res, e
		}
	}
	final, e := s.finalizeASR(resources, recognized.text, o)
	if e != nil {
		return res, e
	}
	if o.present != nil {
		o.present(final)
	}
	path := ""
	if o.save {
		path = p.path
	}
	fast := o.polish && o.provider == "apple_on_device" && o.outputMode == "fast" && runtime.GOOS == "darwin"
	issue := ""
	baseline := final
	polish := func() (string, error) {
		current, e := s.options()
		if e != nil {
			return "", e
		}
		if !current.polish || current.provider != o.provider {
			return final, nil
		}
		o.instruction = current.instruction
		polished, e := s.polishText(ctx, resources, o, final)
		if e != nil {
			return "", e
		}
		current, e = s.options()
		if e != nil {
			return "", e
		}
		if !current.polish || current.provider != o.provider {
			return final, nil
		}
		return o.convertOutput(polished)
	}
	if o.polish && !fast {
		polished, err := polish()
		if ctx.Err() != nil {
			if !errors.Is(context.Cause(ctx), errShutdown) {
				return res, ctx.Err()
			}
		} else if err != nil {
			issue = polishFailureMessage(err)
		} else {
			final = polished
		}
	}
	if o.save {
		if e = p.verifyLocation(s.root); e != nil {
			if errors.Is(context.Cause(ctx), errShutdown) {
				e = errors.Join(errRecoverySync, e)
			}
			return res, e
		}
	}
	var version *historyRevision
	if fast {
		version = new(historyRevision)
	}
	fresh, saved, e := s.commitFinalization(ctx, id, recognized.raw, baseline, final, path, p.bytes, version)
	if e != nil {
		return res, e
	}
	final = saved
	res = result{text: final, fresh: fresh, bytes: p.bytes, eofToCommit: time.Since(eof)}
	res.issue = strings.TrimSpace(o.words.issue + " " + issue)
	committed = true
	if fresh && o.present != nil && o.polish && !fast {
		o.present(final)
	}
	if !o.save {
		if e = p.discard(); e != nil {
			if errors.Is(context.Cause(ctx), errShutdown) {
				e = errors.Join(errRecoverySync, e)
			}
			return res, e
		}
	}
	if errors.Is(context.Cause(ctx), errShutdown) {
		return res, errShutdown
	}
	if fast && fresh {
		// The live delivery callback reads current output switches before acting.
		if !o.fileInput && o.baseline != nil {
			res.baselineHandled = true
			res.issue = strings.TrimSpace(res.issue + " " + o.baseline(final))
		}
		candidate, err := polish()
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if err != nil {
			res.issue = strings.TrimSpace(res.issue + " " + polishFailureMessage(err))
			return res, nil
		}
		// Recheck the current policy and baseline in SQLite to reject stale results.
		applied, err := s.applyFastPolish(ctx, id, *version, candidate)
		if err != nil {
			return res, err
		}
		if !applied {
			res.issue = strings.TrimSpace(res.issue + " 未套用延後潤稿，已保留目前歷史")
		} else if o.present != nil {
			o.present(candidate)
		}
	}
	return res, nil
}

// Once ASR and deterministic finalization have finished, an orderly Quit
// can save their baseline without waiting for a provider or delivering text.
// Explicit discard keeps its normal context and durable discard precedence.
func (s *store) commitFinalization(ctx context.Context, id, raw, baseline, final, path string, size int64, version *historyRevision) (bool, string, error) {
	fresh, err := s.record(ctx, id, raw, final, path, size, version)
	if err == nil || errors.Is(err, errDiscard) || !errors.Is(context.Cause(ctx), errShutdown) {
		return fresh, final, err
	}
	recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	fresh, err = s.commit(recovery, id, raw, baseline, path, size)
	if errors.Is(err, errDiscard) {
		return false, "", err
	}
	if err != nil {
		return false, "", errors.Join(errRecoverySync, err)
	}
	return fresh, baseline, nil
}
