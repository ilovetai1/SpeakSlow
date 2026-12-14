package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"time"
)

func safeCode(e error) string {
	if e == nil {
		return "ok"
	}
	if errors.Is(e, errRecoverySync) {
		return errRecoverySync.Error()
	}
	if errors.Is(e, context.Canceled) {
		return "cancelled"
	}
	for _, code := range []string{"audio_too_long", "media_decode_timeout", "media_source_changed", "assets_not_ready", "invalid_speech_profile", "device_unsupported", "audio_backpressure", "audio_format", "audio_too_short", "no_speech", "microphone_denied", "microphone_unavailable", "microphone_interrupted", "speech_helper_timeout", "speech_helper_exited", "speech_helper_write", "speech_analysis_failed", "sherpa_failed", "target_changed", "accessibility_required", "capture_timeout", "paste_failed", "unsupported_setting", "text_conversion_failed", "text_conversion_unavailable", "text_conversion_protocol"} {
		if e.Error() == code {
			return code
		}
	}
	return "operation_failed"
}
func runMain() error {
	base, e := os.UserConfigDir()
	if e != nil {
		return e
	}
	profile := flag.String("profile", filepath.Join(base, "SpeakSlow-v3-candidate"), "isolated candidate data directory")
	file := flag.String("transcribe", "", "transcribe 16 kHz mono PCM16 WAV into candidate history")
	snapshot := flag.String("import-copy", "", "import a standalone v2 .snapshot into a new --profile")
	media := flag.String("import-audio", "", "directory of separate audio copies referenced by the snapshot")
	retry := flag.Int64("retry-id", 0, "recognize saved audio again in the same history row")
	recovery := flag.String("import-interrupted", "", "directory of separate v2 recovery artifact copies")
	allowMissing := flag.Bool("allow-missing-audio", false, "keep history rows whose referenced media copies are absent during import")
	flag.Parse()
	if *allowMissing && *snapshot == "" {
		return errors.New("-allow-missing-audio requires -import-copy")
	}
	root, e := filepath.Abs(*profile)
	if e != nil {
		return e
	}
	if *snapshot != "" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		report, err := importWithOptions(ctx, *snapshot, root, *media, *recovery, importOptions{allowMissing: *allowMissing})
		if err != nil {
			return errors.New(importIssue(err))
		}
		if *allowMissing {
			fmt.Printf("history_rows=%d missing_audio_rows=%d copied_audio_files=%d\n", report.History, report.MissingRows, report.AudioFiles)
		}
		return nil
	}
	if e = checkProfile(root); e != nil {
		return e
	}
	if e = os.MkdirAll(root, 0700); e != nil {
		return e
	}
	// SQLite releases this OS-backed lock on process exit, including crashes.
	lock, e := sql.Open("sqlite3", dbURI(filepath.Join(root, "instance.sqlite3"), "_busy_timeout=0"))
	if e != nil {
		return e
	}
	defer lock.Close()
	conn, e := lock.Conn(context.Background())
	if e != nil {
		return e
	}
	defer conn.Close()
	if _, e = conn.ExecContext(context.Background(), "BEGIN EXCLUSIVE"); e != nil {
		return errors.New("profile already in use")
	}
	s, e := openStore(root)
	if e != nil {
		return e
	}
	defer s.Close()
	defer s.ollama.release(true)
	if runtime.GOOS == "darwin" && *file == "" && *retry == 0 {
		s.retention = s.beginRetention(time.Now())
	}
	if e = s.recoverWithRetention(s.retention); e != nil {
		return e
	}
	exe, e := os.Executable()
	if e != nil {
		return e
	}
	resources := filepath.Join(filepath.Dir(exe), "resources")
	if runtime.GOOS == "darwin" {
		resources = filepath.Join(filepath.Dir(exe), "..", "Resources")
	}
	if *retry != 0 {
		return s.retry(context.Background(), resources, *retry)
	}
	if *file != "" {
		started := time.Now()
		res, e := s.transcribeFile(context.Background(), resources, uid(), *file, nil)
		if e != nil {
			return e
		}
		if res.issue != "" {
			fmt.Fprintln(os.Stderr, res.issue)
		}
		fmt.Printf("history_committed=%t pcm_bytes=%d elapsed_ms=%d eof_to_commit_us=%d\n", res.fresh, res.bytes, time.Since(started).Milliseconds(), res.eofToCommit.Microseconds())
		return nil
	}
	return desktopUI(s, resources)
}
func main() {
	if len(os.Args) == 2 && os.Args[1] == "-owned-ollama" {
		if superviseOllama() != nil {
			os.Exit(1)
		}
		return
	}
	if e := runMain(); e != nil {
		fmt.Fprintln(os.Stderr, "SpeakSlow:", e)
		os.Exit(1)
	}
}
