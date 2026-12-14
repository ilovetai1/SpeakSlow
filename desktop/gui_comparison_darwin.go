package main

/*
#include <stdlib.h>
void nativeComparisonProgress(long long,int,char*);
void nativeComparisonResult(long long,char*);
*/
import "C"
import (
	"context"
	"unsafe"
)

//export goStartHistoryComparison
func goStartHistoryComparison(row C.longlong, profile *C.char, reverse C.int) C.longlong {
	speech := C.GoString(profile)
	ui.Lock()
	if row <= 0 || (speech != "accurate" && speech != "responsive") || ui.quitting || ui.job != nil {
		ui.Unlock()
		return 0
	}
	j := newJobLocked(true)
	j.comparing = true
	ui.Unlock()
	status("正在比較 Apple 辨識模式", true)
	go func() {
		defer close(j.done)
		result, err := ui.db.compareHistory(j.ctx, ui.resources, int64(row), speech, reverse != 0, func(n int, profile string) {
			withString(profile, func(p *C.char) { C.nativeComparisonProgress(C.longlong(j.gen), C.int(n), p) })
		})
		ui.Lock()
		defer ui.Unlock()
		message := "Apple 語音比較完成"
		var reply any = result
		if cause := context.Cause(j.ctx); cause != nil {
			message = "比較已取消"
			reply = map[string]string{"Issue": message}
		} else if err != nil {
			message = "無法完成比較 · " + historyRetryMessage(err)
			reply = map[string]string{"Issue": message}
		} else if result.Passes[0].Issue != "" || result.Passes[1].Issue != "" {
			message = "Apple 語音比較有未完成項目"
		}
		payload := historyJSON(reply, nil)
		C.nativeComparisonResult(C.longlong(j.gen), payload)
		C.free(unsafe.Pointer(payload))
		j.cancel(nil)
		ui.job = nil
		status(message, false)
		startNextFileLocked()
	}()
	return C.longlong(j.gen)
}

//export goComparisonScore
func goComparisonScore(reference *C.char, n C.int, hypothesis *C.char, m C.int) *C.char {
	return C.CString(comparisonScore(C.GoStringN(reference, n), C.GoStringN(hypothesis, m)))
}
