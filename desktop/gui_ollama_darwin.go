package main

/*
#include <stdlib.h>
void nativeOllamaFinished(char *);
*/
import "C"
import (
	"context"
	"errors"
	"unsafe"
)

func ollamaMessage(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errLocalModel):
		return "找不到可用的本機文字模型，請重新整理後選取"
	case errors.Is(err, errOllamaService):
		return "本機 Ollama 服務無法使用"
	case errors.Is(err, errOllamaRelease):
		return "釋放本機模型失敗，請檢查 Ollama"
	case errors.Is(err, errPolishTimeout) || errors.Is(err, context.DeadlineExceeded):
		return "本機 Ollama 請求逾時"
	case errors.Is(err, context.Canceled):
		return "本機模型操作已取消"
	case err.Error() == "ollama_not_installed":
		return "找不到已安裝的 Ollama 執行檔"
	case err.Error() == "ollama_start_timeout":
		return "本機 Ollama 服務啟動逾時"
	case err.Error() == "provider_changed":
		return "潤稿設定已變更，請重新確認模型"
	default:
		return "本機模型操作失敗，請檢查設定與儲存空間"
	}
}

//export goOllamaPreferences
func goOllamaPreferences() *C.char { return historyJSON(ui.db.ollamaPreferences()) }

//export goBeginOllamaAction
func goBeginOllamaAction(op, model *C.char) C.int {
	if beginOllamaAction(C.GoString(op), C.GoString(model)) {
		return 1
	}
	return 0
}
func beginOllamaAction(op, model string) bool {
	ui.Lock()
	defer ui.Unlock()
	if ui.quitting || op != "refresh" && op != "use" && op != "enable" && op != "disable" {
		return false
	}
	previous := ui.ollamaViewDone
	if previous != nil && op != "disable" {
		return false
	}
	var release *ollamaRelease
	var persistErr error
	if op == "disable" {
		if ui.ollamaViewCancel != nil {
			ui.ollamaViewCancel()
		}
		persistErr = ui.db.disableLocalPolish()
		release = ui.db.ollama.beginRelease(false)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	ui.ollamaViewDone, ui.ollamaViewCancel = done, cancel
	go func() {
		var models []ollamaModel
		var err error
		var message string
		if previous != nil {
			<-previous
		}
		switch op {
		case "refresh":
			models, err = ui.db.ollama.models(ctx)
			message = "已重新整理本機模型"
			if len(models) == 0 {
				message = "找不到已安裝的本機文字模型"
			}
		case "disable":
			if release != nil {
				<-release.done
				err = release.err
			}
			message = "已釋放本機潤稿資源"
			if persistErr != nil {
				err = persistErr
			}
		default:
			err = ui.db.selectLocalModel(ctx, model, op == "enable")
			message = "已儲存本機潤稿模型"
			if op == "enable" {
				message = "已啟用本機自動潤稿"
			}
		}
		if err != nil {
			message = ollamaMessage(err)
		}
		payload := historyJSON(map[string]any{"Action": op, "OK": err == nil, "Models": models, "Message": message}, nil)
		defer C.free(unsafe.Pointer(payload))
		cancel()
		ui.Lock()
		if ui.ollamaViewDone == done {
			ui.ollamaViewDone, ui.ollamaViewCancel = nil, nil
			if !ui.quitting {
				C.nativeOllamaFinished(payload)
			}
		}
		close(done)
		ui.Unlock()
	}()
	return true
}
