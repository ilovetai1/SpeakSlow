package main

/*
#include <stdlib.h>
void SSLimitObservation(void *,double);
int SSObservationPosition(void *,long long *,long long *,long long *);
char *SSObservationText(void *,long long,int,int *);
int SSWordSpans(const char*,int,int*,int);
*/
import "C"
import (
	"encoding/json"
	"time"
	"unsafe"
)

type axCorrectionField struct{ object unsafe.Pointer }

func (f axCorrectionField) position() (fieldPosition, bool) {
	var n, s, l C.longlong
	ok := C.SSObservationPosition(f.object, &n, &s, &l) != 0
	return fieldPosition{int(n), int(s), int(l)}, ok
}
func (f axCorrectionField) text(start, length int) (string, bool) {
	var size C.int
	p := C.SSObservationText(f.object, C.longlong(start), C.int(length), &size)
	if p == nil {
		return "", false
	}
	defer C.free(unsafe.Pointer(p))
	return C.GoStringN(p, size), true
}
func macWordSpans(s string) []wordSpan {
	if s == "" {
		return nil
	}
	p := C.CString(s)
	defer C.free(unsafe.Pointer(p))
	pairs := make([]C.int, 1000)
	n := int(C.SSWordSpans(p, C.int(len(s)), &pairs[0], 500))
	spans := make([]wordSpan, n)
	for i := range spans {
		spans[i] = wordSpan{int(pairs[2*i]), int(pairs[2*i+1])}
	}
	return spans
}

// Observer entry points, including settings, are invoked by AppKit's main
// thread. A finished delivery releases its job; its generation stays valid
// only until another job, explicit cancellation, profile handoff or shutdown.
var macMonitor correctionMonitor

func observationGeneration(gen int64) bool {
	ui.Lock()
	defer ui.Unlock()
	return !ui.quitting && ui.generation == gen && (ui.job == nil || ui.job.ctx.Err() == nil)
}

//export goCanObserve
func goCanObserve(gen C.longlong, bundle *C.char) C.int {
	if macMonitor.suppressed || !observationGeneration(int64(gen)) {
		return 0
	}
	allowed, err := ui.db.observationPermitted(C.GoString(bundle))
	if err != nil {
		macMonitor.status = "policy_error"
		return 0
	}
	if !allowed {
		return 0
	}
	return 1
}

//export goStartCorrection
func goStartCorrection(gen C.longlong, bundle, text *C.char, size C.int, field unsafe.Pointer) C.int {
	if size > 0 && size <= 4000 && observationGeneration(int64(gen)) &&
		macMonitor.prepare(ui.db, C.GoString(bundle), C.GoStringN(text, size), axCorrectionField{field}) {
		return 1
	}
	return 0
}

//export goSampleCorrection
func goSampleCorrection(gen C.longlong, field unsafe.Pointer) C.int {
	if w := macMonitor.watch; w != nil {
		C.SSLimitObservation(field, C.double(time.Until(w.deadline).Seconds()))
	}
	if macMonitor.poll(ui.db, axCorrectionField{field}, time.Now, macWordSpans, func() bool { return observationGeneration(int64(gen)) }) {
		return 1
	}
	return 0
}

//export goClearCorrection
func goClearCorrection() {
	macMonitor.stop()
}

//export goObservationPreferences
func goObservationPreferences() *C.char {
	p, err := ui.db.observationSettings()
	if macMonitor.suppressed {
		p.Enabled = false
	}
	return historyJSON(struct {
		observationSettings
		Status string `json:"status"`
	}{p, macMonitor.status}, err)
}

//export goSaveObservationSettings
func goSaveObservationSettings(on C.int, data *C.char) C.int {
	var ids []string
	if json.Unmarshal([]byte(C.GoString(data)), &ids) != nil || macMonitor.configure(ui.db, on != 0, ids) != nil {
		return 0
	}
	return 1
}

//export goDisableObservation
func goDisableObservation() C.int {
	macMonitor.stop()
	macMonitor.suppressed = true
	if err := ui.db.set(learningEnabled, false); err != nil {
		macMonitor.status = "off_unsaved"
		return 0
	}
	macMonitor.suppressed = false
	macMonitor.status = ""
	return 1
}
