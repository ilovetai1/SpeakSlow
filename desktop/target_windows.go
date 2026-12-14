package main

/*
#include <windows.h>
static HWND focusedControl(void){
 HWND fg=GetForegroundWindow();if(!fg)return NULL;
 GUITHREADINFO info={0};info.cbSize=sizeof(info);
 if(!GetGUIThreadInfo(GetWindowThreadProcessId(fg,NULL),&info))return NULL;
 return info.hwndFocus;
}
static int typeUnit(HWND target,WCHAR ch){
 DWORD_PTR result=0;
 if(target!=focusedControl())return 0;
 return SendMessageTimeoutW(target,WM_CHAR,ch,1,SMTO_ABORTIFHUNG,1000,&result)!=0;
}
*/
import "C"
import (
	"errors"
	"fyne.io/fyne/v2"
	"golang.design/x/hotkey"
	"unicode/utf16"
)

type targetHandle = C.HWND

func focusedTarget() (targetHandle, error) {
	h := C.focusedControl()
	if h == nil {
		return nil, errors.New("target_missing")
	}
	return h, nil
}
func insertTarget(h targetHandle, text string, _ fyne.Clipboard) error {
	for _, v := range utf16.Encode([]rune(text)) {
		if C.typeUnit(h, C.WCHAR(v)) == 0 {
			return errors.New("target_changed")
		}
	}
	return nil
}
func watchShortcuts(press func(bool)) (func(), error) {
	toggle := hotkey.New([]hotkey.Modifier{hotkey.ModCtrl, hotkey.ModAlt}, hotkey.KeySpace)
	cancel := hotkey.New([]hotkey.Modifier{hotkey.ModCtrl, hotkey.ModAlt}, hotkey.KeyEscape)
	if e := toggle.Register(); e != nil {
		return nil, e
	}
	if e := cancel.Register(); e != nil {
		toggle.Unregister()
		return nil, e
	}
	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-done:
				return
			case <-toggle.Keyup():
				press(false)
			case <-cancel.Keyup():
				press(true)
			}
		}
	}()
	return func() { close(done); toggle.Unregister(); cancel.Unregister() }, nil
}
