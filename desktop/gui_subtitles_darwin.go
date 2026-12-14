package main

/*
#include <stdlib.h>
void nativeSubtitleDone(long long,char*);
*/
import "C"

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

type subtitlePreview struct {
	generation    int64
	document      subtitleDocument
	confirmedPath string
	confirmed     os.FileInfo
}

func subtitleIssue(err error) string {
	if errors.Is(err, context.Canceled) || errors.Is(err, errDiscard) || errors.Is(err, errShutdown) {
		return "已取消字幕辨識"
	}
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return "另一個工作正在儲存此檔案，請再確認"
	}
	if errors.Is(err, syscall.ENOSPC) {
		return "空間不足，字幕未儲存"
	}
	if errors.Is(err, os.ErrNotExist) {
		return "找不到選取的來源或目的資料夾"
	}
	if errors.Is(err, os.ErrPermission) {
		return "沒有權限讀取來源或寫入目的地"
	}
	switch err.Error() {
	case "media_decode_timeout":
		return "媒體解碼逾時，未產生字幕"
	case "subtitle_timing", "speech_result_range", "speech_result_after_final":
		return "語音引擎未提供可靠的時間軸，無法產生字幕"
	case "subtitle_invalid_text":
		return "字幕分段缺少有效文字"
	case "subtitle_destination":
		return "請指定有效的 .srt 檔案，並與輸入媒體分開"
	case "subtitle_destination_changed":
		return "目的檔案已變更，請重新確認"
	case "subtitle_source_changed", "media_source_changed":
		return "來源媒體已變更，請重新選取"
	case "subtitle_source", "audio_conversion_failed":
		return "無法解碼音軌，請確認來源是支援的本機媒體檔"
	case "no_speech":
		return "沒有辨識到語音，未產生字幕"
	case "audio_too_long":
		return "音檔超過可處理的長度"
	default:
		return macErrorText(err)
	}
}

//export goBeginSubtitle
func goBeginSubtitle(source *C.char) C.longlong {
	path := C.GoString(source)
	if !filepath.IsAbs(path) {
		return 0
	}
	ui.Lock()
	defer ui.Unlock()
	if ui.quitting || ui.job != nil {
		return 0
	}
	j := newJobLocked(true)
	j.subtitle = true
	p := &subtitlePreview{generation: j.gen}
	ui.subtitle = p
	status("正在辨識字幕", true)
	go func() {
		defer close(j.done)
		doc, err := ui.db.subtitleFile(j.ctx, ui.resources, path)
		ui.Lock()
		defer ui.Unlock()
		if cause := context.Cause(j.ctx); cause != nil {
			err = cause
		}
		j.cancel(nil)
		message := "字幕已就緒"
		if err != nil {
			message = subtitleIssue(err)
		}
		if ui.subtitle == p && !ui.quitting {
			if err == nil {
				p.document = doc
			} else {
				ui.subtitle = nil
			}
			withString(message, func(ptr *C.char) { C.nativeSubtitleDone(C.longlong(j.gen), ptr) })
		}
		ui.job = nil
		status(message, false)
		startNextFileLocked()
	}()
	return C.longlong(j.gen)
}

//export goSubtitleText
func goSubtitleText(gen C.longlong, count *C.int) *C.char {
	ui.Lock()
	defer ui.Unlock()
	if p := ui.subtitle; p != nil && p.generation == int64(gen) && p.document.cues > 0 {
		*count = C.int(p.document.cues)
		return C.CString(p.document.text)
	}
	return nil
}

//export goCancelSubtitle
func goCancelSubtitle(gen C.longlong) {
	ui.Lock()
	defer ui.Unlock()
	if j := ui.job; j != nil && j.subtitle && j.gen == int64(gen) {
		j.cancel(errDiscard)
	}
}

//export goDiscardSubtitle
func goDiscardSubtitle(gen C.longlong) {
	ui.Lock()
	defer ui.Unlock()
	if p := ui.subtitle; p != nil && p.generation == int64(gen) {
		ui.subtitle = nil
		if j := ui.job; j != nil && j.gen == int64(gen) {
			j.cancel(errDiscard)
		}
	}
}

//export goSaveSubtitle
func goSaveSubtitle(gen C.longlong, target *C.char, replace C.int) *C.char {
	path := C.GoString(target)
	ui.Lock()
	p := ui.subtitle
	if ui.quitting || p == nil || p.generation != int64(gen) || p.document.cues == 0 {
		ui.Unlock()
		return C.CString("請先產生字幕")
	}
	doc := p.document
	var confirmed os.FileInfo
	if replace != 0 {
		if p.confirmedPath != path || p.confirmed == nil {
			ui.Unlock()
			return C.CString("請重新確認目的檔案")
		}
		confirmed = p.confirmed
	}
	p.confirmed, p.confirmedPath = nil, ""
	ui.Unlock()
	err := doc.save(path, confirmed)
	if err == nil {
		return nil
	}
	if replace == 0 && errors.Is(err, os.ErrExist) {
		info, statErr := os.Lstat(path)
		if statErr == nil && info.Mode().IsRegular() && !os.SameFile(doc.source, info) {
			ui.Lock()
			defer ui.Unlock()
			if ui.subtitle == p {
				p.confirmed, p.confirmedPath = info, path
				return C.CString("confirm_replace")
			}
		}
	}
	return C.CString(subtitleIssue(err))
}
