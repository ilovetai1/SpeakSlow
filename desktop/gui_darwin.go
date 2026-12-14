package main

/*
#cgo CFLAGS: -fobjc-arc -mmacosx-version-min=27.0
#cgo LDFLAGS: -framework Cocoa -framework CoreText -framework Carbon -framework AVFoundation -framework CoreMedia -framework AudioToolbox -framework ApplicationServices
#include <stdlib.h>
#include <fcntl.h>
static inline int historyFD(int fd) {return fcntl(fd,F_DUPFD_CLOEXEC,0);}
void nativeRun(void);
void nativeShutdownReady(int);
void nativeBegin(long long,char*,int);
void nativeStop(long long);
void nativeStatus(char*,int);
void nativeNotice(char*);
void nativeResultChanged(void);
void nativeFileQueueChanged(void);
int nativeBaseline(long long,char*,size_t,char**);
void nativeFinish(long long,char*,size_t,int,char*);
void nativeHistoryPage(long long,char*);
void nativeHistoryPreview(char*,char*);
*/
import "C"
import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"unsafe"
)

func init() { runtime.LockOSThread() }

type liveJob struct {
	comparing           bool
	subtitle            bool
	stopBundle          string
	id                  string
	gen                 int64
	ctx                 context.Context
	cancel              context.CancelCauseFunc
	pcm                 *pcmStream
	stopping            bool
	done                chan struct{}
	discardMarkerFailed bool
	shutdownFailed      bool
}

var ui struct {
	subtitle *subtitlePreview
	sync.Mutex
	db                   *store
	resources            string
	generation           int64
	resultText           string
	previewText          string
	resultRefreshPending bool
	resultGeneration     int64
	job                  *liveJob
	files                fileQueue
	quitting             bool
	importCancel         context.CancelFunc
	importDone           chan struct{}
	dictionaryCancel     context.CancelFunc
	dictionaryDone       chan struct{}
	ollamaViewCancel     context.CancelFunc
	ollamaViewDone       chan struct{}
	previews             historyPreviews
	historyCancel        context.CancelFunc
	historyDone          chan struct{}
}

func withString(s string, fn func(*C.char)) {
	p := C.CString(s)
	defer C.free(unsafe.Pointer(p))
	fn(p)
}
func status(s string, active bool) {
	var n C.int
	if active {
		n = 1
	}
	withString(s, func(p *C.char) { C.nativeStatus(p, n) })
}
func notice(message string) { withString(message, func(p *C.char) { C.nativeNotice(p) }) }
func macErrorText(e error) string {
	code := safeCode(e)
	switch code {
	case "audio_too_long":
		return "音檔超過可處理的長度"
	case "media_decode_timeout":
		return "媒體解碼逾時"
	case "media_source_changed":
		return "讀取期間來源音檔已變更"
	case "speech_helper_timeout":
		return "Apple 語音服務逾時"
	case "speech_helper_exited", "speech_helper_write":
		return "Apple 語音服務已中斷"
	case "microphone_denied":
		return "請在系統設定允許使用麥克風"
	case "microphone_unavailable":
		return "無法開啟選取的麥克風"
	case "microphone_interrupted":
		return "麥克風輸入已中斷"
	case "capture_timeout":
		return "等候麥克風音訊逾時"
	case "assets_not_ready":
		return "請從選單檢查台灣中文語音資產"
	case "recording_recovery_write_failed":
		return "救援音檔寫入失敗"
	default:
		return code
	}
}
func fileErrorText(err error) string {
	switch {
	case errors.Is(err, errRecoverySync):
		return macErrorText(err)
	case errors.Is(err, errTruncatedWAV):
		return "WAV 檔案不完整"
	case errors.Is(err, os.ErrNotExist):
		return "檔案已不存在"
	case errors.Is(err, os.ErrPermission):
		return "沒有讀取音檔或寫入資料夾的權限"
	case err.Error() == "audio_conversion_failed":
		return "無法解碼音檔"
	case err.Error() == "audio_too_short":
		return "錄音太短"
	case err.Error() == "no_speech":
		return "沒有辨識到語音"
	default:
		return macErrorText(err)
	}
}
func historyRetryMessage(err error) string {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "找不到附錄音的歷史紀錄"
	case errors.Is(err, os.ErrNotExist):
		return "音檔不存在"
	case err.Error() == "history_changed":
		return "歷史內容已變更，請重新選取"
	case err.Error() == "audio_conversion_failed":
		return "音檔無法轉換"
	case err.Error() == "recording_outside_profile" || err.Error() == "invalid_recording":
		return "錄音參照無效"
	default:
		return macErrorText(err)
	}
}
func desktopUI(s *store, res string) error { ui.db = s; ui.resources = res; C.nativeRun(); return nil }

// Caller holds ui.Mutex. A job owns its worker through helper and file cleanup.
func newJobLocked(stopping bool) *liveJob {
	ui.generation++
	ctx, cancel := context.WithCancelCause(context.Background())
	j := &liveJob{id: uid(), gen: ui.generation, ctx: ctx, cancel: cancel, stopping: stopping, done: make(chan struct{})}
	ui.job = j
	return j
}

// Caller owns ui.Mutex. Native refreshes read the latest value on the main
// thread so delayed callbacks cannot repaint an earlier job.
func setResultLocked(text string) {
	if ui.resultText != text || ui.previewText != "" {
		ui.resultText = text
		ui.previewText = ""
		refreshResultLocked()
	}
}

func refreshResultLocked() {
	if !ui.resultRefreshPending {
		ui.resultRefreshPending = true
		C.nativeResultChanged()
	}
}

func (j *liveJob) preview(text string) {
	ui.Lock()
	defer ui.Unlock()
	if ui.job != j || ui.resultGeneration != j.gen || ui.previewText == text {
		return
	}
	if text != "" && (ui.quitting || j.ctx.Err() != nil || (j.pcm != nil && j.stopping) || ui.resultText != "") {
		return
	}
	ui.previewText = text
	refreshResultLocked()
}

func clearPreviewLocked() {
	if ui.previewText != "" {
		ui.previewText = ""
		refreshResultLocked()
	}
}

func (j *liveJob) present(text string) {
	ui.Lock()
	defer ui.Unlock()
	if ui.job == j && !ui.quitting && j.ctx.Err() == nil {
		setResultLocked(text)
	}
}

//export goSessionText
func goSessionText(size *C.size_t) *C.char {
	ui.Lock()
	defer ui.Unlock()
	*size = C.size_t(len(ui.resultText))
	return C.CString(ui.resultText)
}

//export goUsageCounts
func goUsageCounts(uses, characters *C.longlong) C.int {
	var count, chars int64
	if err := ui.db.QueryRow("SELECT count(*),coalesce(sum(length(coalesce(processed_text,text,raw_text,''))),0) FROM transcriptions").Scan(&count, &chars); err != nil {
		return 0
	}
	*uses, *characters = C.longlong(count), C.longlong(chars)
	return 1
}

//export goSessionDisplay
func goSessionDisplay(size *C.size_t, provisional *C.int) *C.char {
	ui.Lock()
	defer ui.Unlock()
	ui.resultRefreshPending = false
	text := ui.resultText
	*provisional = 0
	if ui.previewText != "" {
		text = ui.previewText
		*provisional = 1
	}
	*size = C.size_t(len(text))
	return C.CString(text)
}

//export goBeginShutdown
func goBeginShutdown() C.int {
	ui.Lock()
	defer ui.Unlock()
	if ui.quitting {
		return 1
	}
	ui.quitting = true
	clearPreviewLocked()
	pendingOllama := ui.ollamaViewDone
	if ui.ollamaViewCancel != nil {
		ui.ollamaViewCancel()
	}
	localRelease := ui.db.ollama.beginRelease(true)
	pendingDictionary := ui.dictionaryDone
	if ui.dictionaryCancel != nil {
		ui.dictionaryCancel()
	}
	pendingImport := ui.importDone
	if ui.importCancel != nil {
		ui.importCancel()
	}
	pendingRead := cancelHistoryReadLocked()
	pendingPreview := ui.previews.discard("")
	j := ui.job
	if j == nil && pendingRead == nil && pendingPreview == nil && pendingImport == nil && pendingDictionary == nil && pendingOllama == nil && localRelease == nil {
		return 0
	}
	if j != nil {
		j.stopping = true
		j.cancel(errShutdown)
	}
	go func() {
		if pendingOllama != nil {
			<-pendingOllama
		}
		if localRelease != nil {
			<-localRelease.done
		}
		if pendingDictionary != nil {
			<-pendingDictionary
		}
		if pendingImport != nil {
			<-pendingImport
		}
		if pendingPreview != nil {
			<-pendingPreview
		}
		if pendingRead != nil {
			<-pendingRead
		}
		if j != nil {
			<-j.done
		}
		ui.Lock()
		failed := j != nil && j.shutdownFailed
		ui.Unlock()
		if failed {
			C.nativeShutdownReady(0)
		} else {
			C.nativeShutdownReady(1)
		}
	}()
	return 1
}

//export goResumeAfterQuitFailure
func goResumeAfterQuitFailure() {
	ui.Lock()
	defer ui.Unlock()
	ui.quitting = false
	ui.db.ollama.mu.Lock()
	ui.db.ollama.closed = false
	ui.db.ollama.mu.Unlock()
	startNextFileLocked()
}

//export goToggle
func goToggle(bundle *C.char) C.longlong {
	ui.Lock()
	defer ui.Unlock()
	if ui.quitting {
		return 0
	}
	if j := ui.job; j != nil {
		if !j.stopping {
			clearPreviewLocked()
			j.stopBundle = C.GoString(bundle)
			j.stopping = true
			C.nativeStop(C.longlong(j.gen))
			status("正在定稿", true)
		}
		return 0
	}
	j := newJobLocked(false)
	ui.resultGeneration = j.gen
	setResultLocked("")
	j.pcm = newPCM(j.ctx, j.cancel)
	status("準備中", true)
	go processLive(j)
	return C.longlong(j.gen)
}
func processLive(j *liveJob) {
	defer close(j.done)
	o, e := ui.db.options()
	o.stoppedBundle = func() string { ui.Lock(); defer ui.Unlock(); return j.stopBundle }
	o.preview, o.present = j.preview, j.present
	o.baseline = func(text string) string {
		var issue *C.char
		var submitted C.int
		withString(text, func(p *C.char) { submitted = C.nativeBaseline(C.longlong(j.gen), p, C.size_t(len(text)), &issue) })
		if submitted != 0 {
			return ""
		}
		if issue == nil {
			return "無法確認輸入，請從歷史複製文字"
		}
		defer C.free(unsafe.Pointer(issue))
		return C.GoString(issue)
	}
	var r result
	ready := func() {
		ui.Lock()
		defer ui.Unlock()
		if !j.stopping && j.ctx.Err() == nil {
			var legacy C.int
			if o.legacyMic {
				legacy = 1
			}
			withString(o.mic, func(p *C.char) { C.nativeBegin(C.longlong(j.gen), p, legacy) })
		}
	}
	if e == nil {
		r, e = ui.db.run(j.ctx, ui.resources, j.id, o, ready, j.pcm)
	}
	ui.Lock()
	j.shutdownFailed = errors.Is(e, errRecoverySync) && errors.Is(context.Cause(j.ctx), errShutdown)
	if cause := context.Cause(j.ctx); cause != nil && !errors.Is(e, errRecoverySync) && !errors.Is(e, errDiscardCleanup) {
		e = cause
	}
	code := "已存入歷史"
	paste := C.int(0)
	if r.issue != "" {
		code = r.issue
	}
	if e == nil && r.fresh && !r.baselineHandled {
		paste = 1
	}
	if e != nil {
		code = macErrorText(e)
		if errors.Is(context.Cause(j.ctx), errDiscard) {
			code = j.discardStatus(e)
		}
	}
	j.stopping = true
	ui.Unlock()
	// Delivery runs on the main event loop and rechecks cancellation there.
	withString(code, func(message *C.char) {
		withString(r.text, func(p *C.char) { C.nativeFinish(C.longlong(j.gen), p, C.size_t(len(r.text)), paste, message) })
	})
}

//export goActive
func goActive(gen C.longlong) C.int {
	ui.Lock()
	defer ui.Unlock()
	if j := ui.job; j != nil && j.gen == int64(gen) && !j.stopping && j.ctx.Err() == nil {
		return 1
	}
	return 0
}

//export goOutputFlags
func goOutputFlags() C.int {
	o, err := ui.db.outputSettings()
	if err != nil {
		return -1
	}
	var flags C.int
	if o.paste {
		flags |= 1
	}
	if o.enter {
		flags |= 2
	}
	return flags
}

//export goDelivery
func goDelivery(gen C.longlong) C.int {
	ui.Lock()
	defer ui.Unlock()
	if j := ui.job; !ui.quitting && j != nil && j.gen == int64(gen) && j.ctx.Err() == nil {
		return 1
	}
	return 0
}

//export goReleased
func goReleased(gen C.longlong) {
	ui.Lock()
	defer ui.Unlock()
	if j := ui.job; j != nil && j.gen == int64(gen) {
		j.cancel(nil)
		ui.job = nil
		startNextFileLocked()
	}
}

func (j *liveJob) discardStatus(err error) string {
	if errors.Is(err, errDiscardCleanup) {
		return "已取消輸入，錄音清理失敗"
	}
	if j.discardMarkerFailed {
		return "已取消輸入，取消標記儲存失敗"
	}
	return "已取消"
}

// Caller holds ui.Mutex while the durable decision is made. On a crash a
// committed receipt wins; otherwise recovery recognizes the discarded job.
func (j *liveJob) discard(s *store) {
	j.stopping = true
	if _, err := s.Exec("INSERT OR IGNORE INTO recording_discards(job_id) VALUES(?)", j.id); err != nil {
		j.discardMarkerFailed = true
	}
	j.cancel(errDiscard)
}

//export goCancel
func goCancel() {
	ui.Lock()
	defer ui.Unlock()
	if j := ui.job; !ui.quitting && j != nil && j.ctx.Err() == nil {
		if j.subtitle || j.comparing {
			j.cancel(errDiscard)
			return
		}
		if ui.resultGeneration == j.gen {
			setResultLocked("")
		}
		j.discard(ui.db)
		C.nativeStop(C.longlong(j.gen))
	}
}

//export goFail
func goFail(gen C.longlong, code *C.char) {
	ui.Lock()
	defer ui.Unlock()
	if j := ui.job; j != nil && j.gen == int64(gen) {
		clearPreviewLocked()
		j.cancel(errors.New(C.GoString(code)))
	}
}

//export goPCM
func goPCM(gen C.longlong, p unsafe.Pointer, n C.int) {
	ui.Lock()
	defer ui.Unlock()
	j := ui.job
	if j == nil || j.gen != int64(gen) || j.pcm == nil {
		return
	}
	if n <= 0 || n > 6400 || p == nil {
		j.cancel(errors.New("audio_format"))
		return
	}
	j.pcm.push(unsafe.Slice((*byte)(p), int(n)))
}

//export goEnded
func goEnded(gen C.longlong) {
	ui.Lock()
	defer ui.Unlock()
	if j := ui.job; j != nil && j.gen == int64(gen) && j.pcm != nil {
		j.pcm.close()
	}
}

//export goMicrophonePreference
func goMicrophonePreference(legacy *C.int) *C.char {
	uid, pending, err := ui.db.microphonePreference()
	if err != nil {
		return nil
	}
	if pending {
		*legacy = 1
	} else {
		*legacy = 0
	}
	return C.CString(uid)
}

//export goCopyShortcut
func goCopyShortcut(enabled *C.int) *C.char {
	key, on, err := ui.db.copyShortcut()
	if err != nil {
		return nil
	}
	if on {
		*enabled = 1
	} else {
		*enabled = 0
	}
	return C.CString(key)
}

//export goSaveCopyShortcut
func goSaveCopyShortcut(key *C.char, enabled C.int) C.int {
	if ui.db.saveCopyShortcut(C.GoString(key), enabled != 0) != nil {
		return 0
	}
	return 1
}

//export goRecordingShortcut
func goRecordingShortcut(enabled *C.int) *C.char {
	trigger, on, e := ui.db.recordingShortcut()
	if e != nil {
		return nil
	}
	if on {
		*enabled = 1
	} else {
		*enabled = 0
	}
	return C.CString(trigger)
}

//export goSaveRecordingShortcut
func goSaveRecordingShortcut(trigger *C.char, enabled C.int) C.int {
	ui.Lock()
	defer ui.Unlock()
	if ui.quitting || ui.job != nil {
		return 0
	}
	if e := ui.db.saveRecordingShortcut(C.GoString(trigger), enabled != 0); e != nil {
		return 0
	}
	return 1
}

//export goOption
func goOption(k *C.char) *C.char {
	key := C.GoString(k)
	switch key {
	case "show_controls_on_launch", "window_always_on_top", "close_to_tray", "minimize_to_tray", "auto_line_break", "auto_format_lists":
		value := key == "close_to_tray" || key == "minimize_to_tray"
		if err := ui.db.setting(key, &value); err != nil {
			return C.CString("")
		}
		return C.CString(strconv.FormatBool(value))
	case "window_opacity":
		value := 1.0
		if err := ui.db.setting(key, &value); err != nil {
			return C.CString("")
		}
		return C.CString(strconv.FormatFloat(value, 'f', -1, 64))
	}
	o, e := ui.db.options()
	if e != nil {
		return C.CString("")
	}
	switch C.GoString(k) {
	case "ai_provider":
		return C.CString(o.provider)
	case "ai_model", "ai_base_url":
		value := ""
		if C.GoString(k) == "ai_base_url" {
			value = "https://api.openai.com/v1"
		}
		if e := ui.db.setting(C.GoString(k), &value); e != nil {
			return C.CString("")
		}
		return C.CString(value)
	case "apple_response_profile":
		return C.CString(o.profile)
	case "convert_transcription":
		if o.convertTraditional {
			return C.CString("true")
		}
	case "enable_ai_optimization":
		if o.polish {
			return C.CString("true")
		}
	case "apple_polishing_output_mode":
		return C.CString(o.outputMode)
	case "save_audio":
		if o.save {
			return C.CString("true")
		}
	case "auto_enter_after_paste":
		if o.enter {
			return C.CString("true")
		}
	case "paste_after_transcription":
		if o.paste {
			return C.CString("true")
		}
	}
	return C.CString("false")
}

//export goSet
func goSet(key, value *C.char) {
	k, v := C.GoString(key), C.GoString(value)
	var x any = v
	switch k {
	case "auto_enter_after_paste", "paste_after_transcription", "save_audio", "enable_ai_optimization", "convert_transcription", "show_controls_on_launch", "window_always_on_top", "close_to_tray", "minimize_to_tray", "auto_line_break", "auto_format_lists":
		x = v == "true"
	case "window_opacity":
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || !(n >= 0.3 && n <= 1) {
			notice("透明度設定無效")
			return
		}
		x = n
	}
	if e := ui.db.set(k, x); e != nil {
		notice("設定儲存失敗")
	}
}

func historyJSON(value any, err error) *C.char {
	if err != nil {
		return nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return C.CString(string(data))
}

func cancelHistoryReadLocked() <-chan struct{} {
	if ui.historyCancel != nil {
		ui.historyCancel()
		ui.historyCancel = nil
	}
	return ui.historyDone
}

//export goCancelHistoryRead
func goCancelHistoryRead() { ui.Lock(); defer ui.Unlock(); cancelHistoryReadLocked() }

//export goRequestHistoryPage
func goRequestHistoryPage(query *C.char, before C.longlong, key *C.char, revision C.longlong) {
	search := C.GoString(query)
	var anchor *historyAnchor
	if before != 0 {
		anchor = &historyAnchor{ID: int64(before)}
		if key != nil {
			v := C.GoString(key)
			anchor.Created = &v
		}
	}
	ui.Lock()
	if ui.quitting {
		ui.Unlock()
		return
	}
	previous := cancelHistoryReadLocked()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	ui.historyCancel = cancel
	ui.historyDone = done
	ui.Unlock()
	go func() {
		defer func() {
			cancel()
			ui.Lock()
			if ui.historyDone == done {
				ui.historyCancel = nil
				ui.historyDone = nil
			}
			close(done)
			ui.Unlock()
		}()
		if previous != nil {
			<-previous
		}
		if ctx.Err() != nil {
			return
		}
		page, e := ui.db.historyPage(ctx, search, anchor)
		if ctx.Err() != nil {
			return
		}
		payload := historyJSON(page, e)
		defer C.free(unsafe.Pointer(payload))
		C.nativeHistoryPage(revision, payload)
	}()
}

//export goHistoryDetail
func goHistoryDetail(id C.longlong) *C.char {
	return historyJSON(ui.db.historyDetail(int64(id)))
}

//export goHistoryAudio
func goHistoryAudio(id C.longlong) C.int {
	f, e := ui.db.historyAudio(int64(id))
	if e != nil {
		return -1
	}
	defer f.Close()
	return C.historyFD(C.int(f.Fd()))
}

//export goRetryHistory
func goRetryHistory(id C.longlong) C.longlong {
	if id <= 0 {
		return 0
	}
	return C.longlong(startRetry(int64(id)))
}

//export goCancelHistoryJob
func goCancelHistoryJob(generation C.longlong) {
	ui.Lock()
	defer ui.Unlock()
	if j := ui.job; j != nil && j.gen == int64(generation) {
		j.cancel(context.Canceled)
	}
}

//export goRetry
func goRetry() { startRetry(0) }
func startRetry(id int64) int64 {
	ui.Lock()
	if ui.quitting || ui.job != nil {
		ui.Unlock()
		return 0
	}
	if id == 0 {
		latest, e := ui.db.lastInterrupted()
		if e != nil {
			ui.Unlock()
			notice("查無可救援的錄音或歷史無法讀取")
			return 0
		}
		id = latest
	}
	j := newJobLocked(true)
	ctx, cancel := j.ctx, j.cancel
	ui.Unlock()
	status("重新辨識中", true)
	go func() {
		defer close(j.done)
		err := ui.db.retry(ctx, ui.resources, id)
		ui.Lock()
		cause := context.Cause(ctx)
		cancel(nil)
		ui.job = nil
		if err == nil {
			status("已更新原歷史紀錄", false)
		} else if errors.Is(cause, context.Canceled) || errors.Is(cause, errDiscard) {
			status("已取消重新辨識", false)
		} else {
			status("重新辨識失敗 · "+historyRetryMessage(err), false)
		}
		startNextFileLocked()
		ui.Unlock()
	}()
	return j.gen
}

//export goSpeechAssets
func goSpeechAssets(install C.int) {
	ui.Lock()
	if ui.quitting || ui.job != nil {
		ui.Unlock()
		return
	}
	j := newJobLocked(true)
	ctx, cancel := j.ctx, j.cancel
	ui.Unlock()
	status("檢查語音資產中", true)
	go func() {
		defer close(j.done)
		message := "語音資產檢查失敗"
		o, e := ui.db.options()
		if e == nil {
			a, e := launchApple(ctx, filepath.Join(ui.resources, "apple-speech"), j.id, o.profile)
			if e == nil {
				op := "probe"
				if install != 0 {
					op = "install"
					status("準備語音資產中", true)
				}
				r, e := a.call(op, nil)
				a.close()
				if e == nil {
					switch r.Result.State {
					case "ready":
						message = "台灣中文語音資產已就緒"
					case "needs_download":
						message = "請從選單下載台灣中文語音資產"
					case "downloading":
						message = "系統正在下載語音資產"
					case "unavailable":
						message = "此裝置或語音模式無法使用台灣中文"
					}
				}
			}
		}
		ui.Lock()
		if ctx.Err() != nil {
			message = "已取消"
		}
		cancel(nil)
		ui.job = nil
		status(message, false)
		startNextFileLocked()
		ui.Unlock()
	}()
}

//export goQueueFiles
func goQueueFiles(raw **C.char, count C.int) {
	ui.Lock()
	defer ui.Unlock()
	if ui.quitting || count <= 0 {
		return
	}
	paths := make([]string, 0, int(count))
	for _, path := range unsafe.Slice(raw, int(count)) {
		paths = append(paths, C.GoString(path))
	}
	ui.files.add(paths)
	C.nativeFileQueueChanged()
	startNextFileLocked()
}

//export goFileCount
func goFileCount() C.longlong {
	ui.Lock()
	defer ui.Unlock()
	return C.longlong(len(ui.files.rows))
}

//export goFileCell
func goFileCell(index C.longlong, name C.int) *C.char {
	ui.Lock()
	defer ui.Unlock()
	if index < 0 || int64(index) >= int64(len(ui.files.rows)) {
		return C.CString("")
	}
	row := ui.files.rows[index]
	if name != 0 {
		return C.CString(row.name)
	}
	return C.CString(row.state)
}

// Caller holds ui.Mutex. Queued files use the same lease as a live recording;
// the source path stays local and file jobs never insert into another app.
func startNextFileLocked() {
	if ui.quitting || ui.job != nil || ui.files.done == len(ui.files.rows) {
		return
	}
	path := ui.files.start()
	j := newJobLocked(true)
	ui.resultGeneration = j.gen
	setResultLocked("")
	ctx, cancel := j.ctx, j.cancel
	status("正在辨識音檔", true)
	go func() {
		defer close(j.done)
		r, e := ui.db.transcribeFile(ctx, ui.resources, j.id, path, &filePresentation{result: j.present, preview: j.preview})
		ui.Lock()
		defer ui.Unlock()
		j.shutdownFailed = errors.Is(e, errRecoverySync) && errors.Is(context.Cause(j.ctx), errShutdown)
		message := "音檔已存入歷史"
		if r.issue != "" {
			message = r.issue
		}
		if e != nil {
			if r.fresh {
				message = "後續處理失敗 · " + fileErrorText(e)
			} else {
				message = "音檔辨識失敗 · " + fileErrorText(e)
			}
		}
		if errors.Is(context.Cause(ctx), errDiscard) {
			message = j.discardStatus(e)
		}
		if r.fresh && message != "音檔已存入歷史" {
			message = "已存入歷史 · " + message
		}
		cancel(nil)
		message = ui.files.finish(r.fresh, message)
		status(message, false)
		ui.job = nil
		startNextFileLocked()
	}()
}

//export goConfigureProvider
func goConfigureProvider(provider, base, model, key, mode *C.char) C.int {
	p := C.GoString(provider)
	if p == "ollama" {
		return 0
	} // Local selection is validated by the asynchronous model view.
	ui.Lock()
	if ui.ollamaViewCancel != nil {
		ui.ollamaViewCancel()
	}
	e := ui.db.configureProvider(p, C.GoString(base), C.GoString(model), C.GoString(key), C.GoString(mode))
	var release *ollamaRelease
	if e == nil {
		release = ui.db.ollama.beginRelease(false)
	}
	ui.Unlock()
	if release != nil {
		go func() {
			<-release.done
			if release.err != nil {
				notice(ollamaMessage(release.err))
			}
		}()
	}

	if e != nil {
		if e.Error() == "new_endpoint_needs_key" {
			return 2
		}
		return 0
	}
	return 1
}

//export goEmojiAliases
func goEmojiAliases() *C.char {
	aliases := map[string]string{}
	if err := ui.db.setting("custom_emojis", &aliases); err != nil {
		return nil
	}
	if aliases == nil {
		aliases = map[string]string{}
	}
	data, err := json.Marshal(aliases)
	if err != nil {
		return nil
	}
	return C.CString(string(data))
}

//export goEditEmoji
func goEditEmoji(old, name, value *C.char, remove C.int) C.int {
	if ui.db.editEmoji(C.GoString(old), C.GoString(name), C.GoString(value), remove != 0) != nil {
		return 0
	}
	return 1
}

//export goDictionaryPage
func goDictionaryPage(scoped C.int, query *C.char, offset C.longlong) *C.char {
	scope := "global"
	if scoped != 0 {
		scope = "app"
	}
	return historyJSON(ui.db.dictionaryPage(scope, C.GoString(query), int(offset)))
}

//export goChangeDictionary
func goChangeDictionary(action, data *C.char) *C.char {
	var d editableRule
	if json.Unmarshal([]byte(C.GoString(data)), &d) != nil {
		return C.CString("無法讀取詞條")
	}
	err := ui.db.changeDictionary(C.GoString(action), d)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errRuleChanged):
		return C.CString("詞條已變更，請重新搜尋後再選取")
	case errors.Is(err, errLearningConflict):
		return C.CString("此 App 已有相同的辨識詞")
	case errors.Is(err, errRuleInvalid):
		return C.CString("詞條無效；App 詞彙限 2 到 40 個字母、組合標記、底線或連字號")
	case err.Error() == "missing_dictionary_term":
		return C.CString("請輸入辨識詞")
	default:
		return C.CString("字典未儲存，請檢查資料與儲存空間")
	}
}

//export goLearningRows
func goLearningRows() *C.char { return historyJSON(ui.db.learningRows()) }

//export goDecideLearning
func goDecideLearning(id, token, action *C.char) *C.char {
	err := ui.db.decideLearning(C.GoString(id), C.GoString(token), C.GoString(action))
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errUndoConflict):
		return C.CString("詞條或撤回紀錄已變更，已保留目前字典")
	case errors.Is(err, errLearningStale):
		return C.CString("候選已變更或過期，請重新選取")
	case errors.Is(err, errLearningConflict):
		return C.CString("同一範圍已有相同原詞，請先檢查字典")
	case errors.Is(err, errLearningStore):
		return C.CString("改詞資料格式無效，未儲存變更")
	default:
		return C.CString("無法完成改詞審核，請檢查資料與儲存空間")
	}
}

//export goWritingPreferences
func goWritingPreferences() *C.char { return historyJSON(ui.db.writingPreferences()) }

//export goSaveWritingPreferences
func goSaveWritingPreferences(data *C.char) C.int {
	var p writingPreferences
	if json.Unmarshal([]byte(C.GoString(data)), &p) != nil {
		return 0
	}
	if err := ui.db.saveWritingPreferences(p); err != nil {
		if err.Error() == "polishing_prompt_invalid" {
			return -1
		}
		return 0
	}
	return 1
}

func historyPreviewMessage(err error) string {
	switch {
	case errors.Is(err, errPolishTimeout):
		return "潤稿服務逾時，原有定稿已保留"
	case errors.Is(err, errPolishIncomplete):
		return "潤稿回覆未完成，原有定稿已保留"
	case errors.Is(err, errLocalModel), errors.Is(err, errOllamaService), err.Error() == "ollama_not_installed", err.Error() == "ollama_start_timeout":
		return ollamaMessage(err) + "，原有定稿已保留"
	case errors.Is(err, errHistoryChanged):
		return "歷史已變更，請重新產生預覽"
	case errors.Is(err, errPreviewInvalid):
		return "預覽已失效，請重新產生"
	case errors.Is(err, sql.ErrNoRows):
		return "找不到這筆歷史"
	case err.Error() == "missing_history_baseline":
		return "沒有可潤稿的辨識原文"
	case err.Error() == "provider_changed":
		return "潤稿服務已變更，請重新產生預覽"
	case err.Error() == "api_key_missing":
		return "請先設定潤稿服務的金鑰"
	case err.Error() == "model_missing":
		return "請先設定潤稿模型"
	default:
		return "無法產生預覽，原有定稿已保留"
	}
}

//export goHistoryPolishService
func goHistoryPolishService() *C.char {
	selected, err := ui.db.provider()
	if err != nil {
		return nil
	}
	return C.CString(selected)
}

//export goBeginHistoryPreview
func goBeginHistoryPreview(id C.longlong, provider *C.char) *C.char {
	ui.Lock()
	defer ui.Unlock()
	if ui.quitting || id <= 0 {
		return nil
	}
	token := ui.previews.start(ui.db, ui.resources, int64(id), C.GoString(provider), func(token string, comparison historyComparison, err error) {
		var reply any = comparison
		if err != nil {
			reply = map[string]string{"issue": historyPreviewMessage(err)}
		}
		payload := historyJSON(reply, nil)
		defer C.free(unsafe.Pointer(payload))
		withString(token, func(key *C.char) { C.nativeHistoryPreview(key, payload) })
	})
	return C.CString(token)
}

//export goDiscardHistoryPreview
func goDiscardHistoryPreview(token *C.char) {
	if key := C.GoString(token); key != "" {
		ui.previews.discard(key)
	}
}

//export goApplyHistoryPreview
func goApplyHistoryPreview(id C.longlong, token *C.char) *C.char {
	ui.Lock()
	defer ui.Unlock()
	if ui.quitting {
		return C.CString("應用程式正在結束")
	}
	if err := ui.previews.apply(ui.db, int64(id), C.GoString(token)); err != nil {
		if errors.Is(err, errHistoryChanged) || errors.Is(err, errPreviewInvalid) {
			return C.CString(historyPreviewMessage(err))
		}
		return C.CString("定稿儲存失敗，原內容已保留")
	}
	return nil
}

//export goAudioRetention
func goAudioRetention() *C.char {
	days, err := ui.db.retentionDays()
	return historyJSON(map[string]any{"days": days, "readable": err == nil, "startup": ui.db.retention}, nil)
}

//export goSetAudioRetention
func goSetAudioRetention(days C.int) C.int {
	if ui.db.setRetentionDays(int(days)) != nil {
		return 0
	}
	return 1
}
