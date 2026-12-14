package main

/*
#include <stdlib.h>
void nativeImportResult(char*);
void nativeImportProgress(long long);
*/
import "C"

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"time"
	"unsafe"
)

//export goProfilePath
func goProfilePath() *C.char { return C.CString(ui.db.root) }

//export goBeginImport
func goBeginImport(snapshot, dest, audio, recovery *C.char, allowMissing C.int) C.int {
	src, target, media, rescue := C.GoString(snapshot), C.GoString(dest), C.GoString(audio), C.GoString(recovery)
	ui.Lock()
	defer ui.Unlock()
	if ui.quitting || ui.importDone != nil {
		return 0
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	ui.importDone, ui.importCancel = done, cancel
	go func() {
		last := time.Time{}
		report, err := importWithOptions(ctx, src, target, media, rescue, importOptions{allowMissing: allowMissing != 0, progress: func(files int64) {
			if time.Since(last) >= 250*time.Millisecond && ctx.Err() == nil {
				last = time.Now()
				C.nativeImportProgress(C.longlong(files))
			}
		}})
		var data any = report
		if err != nil {
			data = map[string]string{"issue": importIssue(err)}
		}
		payload := historyJSON(data, nil)
		defer C.free(unsafe.Pointer(payload))
		cancel()
		ui.Lock()
		ui.importDone, ui.importCancel = nil, nil
		C.nativeImportResult(payload)
		close(done)
		ui.Unlock()
	}()
	return 1
}

//export goCancelImport
func goCancelImport() {
	ui.Lock()
	defer ui.Unlock()
	if ui.importCancel != nil {
		ui.importCancel()
	}
}

//export goCheckOpenProfile
func goCheckOpenProfile(path *C.char) *C.char {
	dir := C.GoString(path)
	if !filepath.IsAbs(dir) || checkProfile(dir) != nil {
		return C.CString("請選擇候選資料夾")
	}
	if here, err := os.Stat(ui.db.root); err == nil {
		if next, err := os.Stat(dir); err == nil && os.SameFile(here, next) {
			return C.CString("目前正在使用此資料夾")
		}
	}
	candidate := filepath.Join(dir, "candidate.sqlite3")
	info, err := os.Lstat(candidate)
	if err != nil || !info.Mode().IsRegular() {
		return C.CString("找不到候選歷史資料庫")
	}
	db, err := sql.Open("sqlite3", dbURI(candidate, "immutable=1&mode=ro"))
	if err != nil {
		return C.CString("無法讀取候選資料庫")
	}
	defer db.Close()
	var valid int
	if err = db.QueryRow("SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('transcriptions','settings','dictionary','recording_commits','recording_discards')").Scan(&valid); err != nil || valid != 5 {
		return C.CString("此資料夾不是可開啟的候選資料")
	}
	lockFile := filepath.Join(dir, "instance.sqlite3")
	if _, err = os.Lstat(lockFile); err == nil {
		lock, err := sql.Open("sqlite3", dbURI(lockFile, "mode=ro&_busy_timeout=0"))
		if err != nil {
			return C.CString("無法檢查資料夾使用狀態")
		}
		defer lock.Close()
		if err = lock.QueryRow("SELECT count(*) FROM sqlite_master").Scan(&valid); err != nil {
			return C.CString("資料使用中或無法讀取，請先查看已開啟的候選")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return C.CString("無法檢查資料夾使用狀態")
	}
	return nil
}

//export goCanOpenProfile
func goCanOpenProfile() C.int {
	ui.Lock()
	defer ui.Unlock()
	if ui.quitting || ui.job != nil {
		return 0
	}
	return 1
}
