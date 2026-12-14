//go:build windows || linux

package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/widget"
	"github.com/gen2brain/malgo"
)

type captureJob struct {
	id       string
	ctx      context.Context
	cancel   context.CancelCauseFunc
	stop     chan struct{}
	stopOnce sync.Once
}

// Only the capture goroutine closes the PCM channel, after Uninit has joined
// the hardware callbacks. The worker can drain it before sealing the WAV.
func capture(j *captureJob, mic string, pcm *pcmStream, ready func()) {
	defer pcm.close()
	c, e := malgo.InitContext(nil, malgo.ContextConfig{}, nil)
	if e != nil {
		j.cancel(errors.New("microphone_unavailable"))
		return
	}
	defer c.Free()
	defer c.Uninit()
	config := malgo.DefaultDeviceConfig(malgo.Capture)
	config.SampleRate = 16000
	config.Capture.Format = malgo.FormatS16
	config.Capture.Channels = 1
	config.PeriodSizeInMilliseconds = 100
	if mic != "" {
		devices, e := c.Devices(malgo.Capture)
		if e != nil {
			j.cancel(errors.New("microphone_unavailable"))
			return
		}
		for i := range devices {
			if devices[i].ID.String() == mic {
				config.Capture.DeviceID = devices[i].ID.Pointer()
				break
			}
		}
		if config.Capture.DeviceID == nil {
			j.cancel(errors.New("microphone_unavailable"))
			return
		}
		defer freeDeviceID(config.Capture.DeviceID)
	}
	var closing atomic.Bool
	callbacks := malgo.DeviceCallbacks{Data: func(_ []byte, b []byte, _ uint32) {
		for len(b) > 0 && j.ctx.Err() == nil {
			n := min(len(b), 3200)
			if n%2 != 0 {
				j.cancel(errors.New("audio_format"))
				return
			}
			pcm.push(b[:n])
			b = b[n:]
		}
	}, Stop: func() {
		if !closing.Load() {
			j.cancel(errors.New("microphone_interrupted"))
		}
	}}
	d, e := malgo.InitDevice(c.Context, config, callbacks)
	if e != nil {
		j.cancel(errors.New("microphone_unavailable"))
		return
	}
	defer d.Uninit()
	defer closing.Store(true)
	select {
	case <-j.ctx.Done():
		return
	case <-j.stop:
		return
	default:
	}
	if e = d.Start(); e != nil {
		j.cancel(errors.New("microphone_unavailable"))
		return
	}
	ready()
	select {
	case <-j.ctx.Done():
	case <-j.stop:
	}
}
func desktopUI(s *store, resources string) error {
	a := app.NewWithID("com.speakslow.v3.candidate")
	w := a.NewWindow("SpeakSlow 3 · 語音輸入")
	title := widget.NewLabel("就緒")
	hint := widget.NewLabel("在目標欄位按 Ctrl + Alt + 空白鍵開始／停止，Ctrl + Alt + Esc 取消。")
	history := widget.NewMultiLineEntry()
	history.SetPlaceHolder("錄音歷史")
	history.Wrapping = fyne.TextWrapWord
	refresh := func() {
		rows, e := s.Query("SELECT text FROM transcriptions ORDER BY id DESC LIMIT 100")
		if e != nil {
			title.SetText("歷史讀取失敗")
			return
		}
		defer rows.Close()
		var text string
		for rows.Next() {
			var line string
			if e = rows.Scan(&line); e != nil {
				break
			}
			if text != "" {
				text += "\n\n"
			}
			text += line
		}
		if e != nil || rows.Err() != nil {
			title.SetText("歷史讀取失敗")
			return
		}
		history.SetText(text)
	}
	var active *captureJob
	quitting := false
	toggle := func() {
		if active != nil {
			active.stopOnce.Do(func() { close(active.stop); title.SetText("正在定稿") })
			return
		}
		o, e := s.options()
		if e != nil {
			title.SetText("設定讀取失敗")
			return
		}
		target, targetErr := focusedTarget()
		ctx, cancel := context.WithCancelCause(context.Background())
		j := &captureJob{id: uid(), ctx: ctx, cancel: cancel, stop: make(chan struct{})}
		active = j
		title.SetText("準備麥克風")
		go func() {
			defer cancel(nil)
			pcm := newPCM(ctx, cancel)
			captureDone := make(chan struct{})
			started := false
			ready := func() {
				started = true
				go func() {
					defer close(captureDone)
					capture(j, o.mic, pcm, func() {
						fyne.Do(func() {
							if active == j {
								title.SetText("錄音中")
								w.SetTitle("● 錄音中 · SpeakSlow 3")
							}
						})
					})
				}()
			}
			r, e := s.run(ctx, resources, j.id, o, ready, pcm)
			j.stopOnce.Do(func() { close(j.stop) })
			if started {
				<-captureDone
			}
			fyne.DoAndWait(func() {
				defer func() {
					active = nil
					if quitting {
						a.Quit()
					}
				}()
				w.SetTitle("SpeakSlow 3 · 語音輸入")
				if cause := context.Cause(ctx); cause != nil {
					e = cause
				}
				if e != nil {
					if errors.Is(e, errDiscard) {
						title.SetText("已取消")
					} else {
						title.SetText("錄音失敗 · " + safeCode(e))
					}
					return
				}
				title.SetText("已存入歷史")
				if r.fresh && o.paste {
					if targetErr != nil || insertTarget(target, r.text, w.Clipboard()) != nil {
						title.SetText("目標欄位無法輸入，文字已保存在歷史")
					}
				}
				if r.issue != "" {
					title.SetText(title.Text + " · " + r.issue)
				}
				refresh()
			})
		}()
	}
	cancelRecording := func() {
		if active == nil {
			return
		}
		j := active
		j.cancel(errDiscard)
		if _, e := s.Exec("INSERT OR IGNORE INTO recording_discards(job_id) VALUES(?)", j.id); e != nil {
			title.SetText("取消標記儲存失敗")
		}
	}
	hotkeys, e := watchShortcuts(func(cancel bool) {
		fyne.Do(func() {
			if cancel {
				cancelRecording()
			} else {
				toggle()
			}
		})
	})
	if e != nil {
		return e
	}
	defer hotkeys()
	o, e := s.options()
	if e != nil {
		return e
	}
	save := widget.NewCheck("保存錄音", func(v bool) {
		if e := s.set("save_audio", v); e != nil {
			title.SetText("設定儲存失敗")
		}
	})
	save.Checked = o.save
	paste := widget.NewCheck("輸入到目標欄位", func(v bool) {
		if e := s.set("paste_after_transcription", v); e != nil {
			title.SetText("設定儲存失敗")
		}
	})
	paste.Checked = o.paste
	mic := widget.NewSelect(nil, nil)
	var ids []string
	listDevices := func() {
		c, e := malgo.InitContext(nil, malgo.ContextConfig{}, nil)
		if e != nil {
			title.SetText("麥克風無法列舉")
			return
		}
		defer c.Free()
		defer c.Uninit()
		list, e := c.Devices(malgo.Capture)
		if e != nil {
			title.SetText("麥克風無法列舉")
			return
		}
		labels := []string{"系統預設麥克風"}
		ids = []string{""}
		selected := 0
		for i, dev := range list {
			labels = append(labels, fmt.Sprintf("%d · %s", i+1, dev.Name()))
			ids = append(ids, dev.ID.String())
			if ids[i+1] == o.mic {
				selected = i + 1
			}
		}
		if selected == 0 && o.mic != "" {
			labels = append(labels, "先前選取的麥克風未連接")
			ids = append(ids, o.mic)
			selected = len(ids) - 1
		}
		mic.OnChanged = nil
		mic.SetOptions(labels)
		mic.SetSelectedIndex(selected)
		mic.OnChanged = func(string) {
			i := mic.SelectedIndex()
			if i >= 0 && i < len(ids) {
				if s.set("v3_microphone_uid", ids[i]) != nil {
					title.SetText("設定儲存失敗")
				} else {
					o.mic = ids[i]
				}
			}
		}
	}
	var stopSpeech context.CancelFunc
	readAloud := func() {
		if stopSpeech != nil {
			stopSpeech()
			return
		}
		text, e := s.latest()
		if e != nil || text == "" {
			title.SetText("沒有可朗讀的歷史")
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		stopSpeech = cancel
		go func() {
			e := speakLocal(ctx, text)
			fyne.Do(func() {
				if e != nil && ctx.Err() == nil {
					title.SetText("系統朗讀無法使用")
				}
				cancel()
				stopSpeech = nil
			})
		}()
	}
	editDictionary := func() {
		entries, e := s.entries()
		if e != nil {
			title.SetText("字典讀取失敗")
			return
		}
		labels := []string{"新增項目"}
		for _, d := range entries {
			labels = append(labels, fmt.Sprintf("%d · %s", d.ID, d.Original))
		}
		from, to, category := widget.NewEntry(), widget.NewEntry(), widget.NewEntry()
		enabled := widget.NewCheck("啟用", nil)
		var id int64
		picker := widget.NewSelect(labels, nil)
		picker.OnChanged = func(string) {
			n := picker.SelectedIndex()
			d := dictionaryEntry{Enabled: true}
			if n > 0 {
				d = entries[n-1]
			}
			id = d.ID
			from.SetText(d.Original)
			to.SetText(d.Replacement)
			category.SetText(d.Category)
			enabled.SetChecked(d.Enabled)
		}
		picker.SetSelectedIndex(0)
		dialog.ShowForm("替換字典", "儲存", "取消", []*widget.FormItem{widget.NewFormItem("選取", picker), widget.NewFormItem("辨識詞", from), widget.NewFormItem("替換文字", to), widget.NewFormItem("分類", category), widget.NewFormItem("", enabled)}, func(ok bool) {
			if ok {
				if e := s.putEntry(dictionaryEntry{id, from.Text, to.Text, category.Text, enabled.Checked}); e != nil {
					title.SetText("字典儲存失敗")
				}
			}
		}, w)
	}
	toolbar := container.NewVBox(title, hint, container.NewHBox(widget.NewButton("開始／停止", toggle), widget.NewButton("取消", cancelRecording)), container.NewHBox(save, paste), container.NewHBox(widget.NewButton("編輯字典", editDictionary), widget.NewButton("朗讀／停止", readAloud)), container.NewBorder(nil, nil, nil, widget.NewButton("更新裝置", listDevices), mic))
	listDevices()
	refresh()
	w.SetContent(container.NewBorder(toolbar, nil, nil, nil, history))
	w.Resize(fyne.NewSize(540, 420))
	quit := func() {
		if stopSpeech != nil {
			stopSpeech()
		}
		if active != nil {
			quitting = true
			active.cancel(errors.New("shutdown"))
			return
		}
		a.Quit()
	}
	if tray, ok := a.(desktop.App); ok {
		tray.SetSystemTrayMenu(fyne.NewMenu("SpeakSlow", fyne.NewMenuItem("顯示控制面板", w.Show), fyne.NewMenuItem("結束", quit)))
		w.SetCloseIntercept(w.Hide)
	} else {
		w.SetCloseIntercept(quit)
	}
	w.ShowAndRun()
	return nil
}
