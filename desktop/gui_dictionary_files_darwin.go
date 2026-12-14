package main

/*
#cgo LDFLAGS: -framework UniformTypeIdentifiers
#include <stdlib.h>
void SSDictionaryFileFinished(void*,char*);
*/
import "C"

import (
	"context"
	"errors"
	"os"
	"syscall"
	"unsafe"

	sqlite3 "github.com/mattn/go-sqlite3"
)

func exchangeIssue(err error) string {
	var se sqlite3.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "已取消字典檔案操作"
	case errors.Is(err, errDictionaryFile):
		return "字典檔案無效，請檢查格式、欄位與詞條範圍"
	case errors.Is(err, errLearningConflict):
		return "同一 App 已有相同辨識詞，未匯入任何詞條"
	case errors.Is(err, errLearningStore):
		return "現有 App 詞條或撤回紀錄無法讀取"
	case errors.Is(err, errExportChanged):
		return "檔案或全域字典已變更，請重新核對"
	case errors.Is(err, errExportTarget):
		return "請指定一般 JSON 或 CSV 檔案"
	case errors.Is(err, os.ErrNotExist):
		return "找不到來源檔案或目的資料夾"
	case errors.Is(err, os.ErrPermission):
		return "無法讀取來源或寫入目的地"
	case errors.Is(err, syscall.ENOSPC), errors.As(err, &se) && se.Code == sqlite3.ErrFull:
		return "磁碟空間不足，字典檔案操作未完成"
	default:
		return "字典檔案操作失敗，請檢查檔案與儲存空間"
	}
}

// Reserve the operation before returning to AppKit so even an immediate
// Cancel or Quit observes the registered worker.
//
//export goBeginDictionaryFile
func goBeginDictionaryFile(action, path, token *C.char, view unsafe.Pointer) C.int {
	a, p, t := C.GoString(action), C.GoString(path), C.GoString(token)
	ui.Lock()
	defer ui.Unlock()
	if ui.quitting || ui.dictionaryDone != nil {
		return 0
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	ui.dictionaryDone, ui.dictionaryCancel = done, cancel
	db := ui.db
	go func() {
		var report exchangeReport
		var err error
		switch {
		case a == "merge" && t == "":
			report, err = db.importDictionary(ctx, p, false, "")
		case a == "replace" && t == "" || a == "confirmReplace" && t != "":
			report, err = db.importDictionary(ctx, p, true, t)
		case a == "export" && t == "" || a == "confirmExport" && t != "":
			report, err = db.exportDictionary(ctx, p, t)
		default:
			err = errDictionaryFile
		}
		if err == nil && report.Confirm != "" && ctx.Err() != nil {
			err = ctx.Err()
		}
		var result any = report
		if err != nil {
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			result = map[string]string{"Issue": exchangeIssue(err)}
		}
		raw := historyJSON(result, nil)
		defer C.free(unsafe.Pointer(raw))
		cancel()
		ui.Lock()
		ui.dictionaryDone, ui.dictionaryCancel = nil, nil
		C.SSDictionaryFileFinished(view, raw)
		close(done)
		ui.Unlock()
	}()
	return 1
}

//export goCancelDictionaryFile
func goCancelDictionaryFile() {
	ui.Lock()
	defer ui.Unlock()
	if ui.dictionaryCancel != nil {
		ui.dictionaryCancel()
	}
}
