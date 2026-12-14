package main

import (
	"context"
	"errors"
	"fyne.io/fyne/v2"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type targetHandle string

func focusedTarget() (targetHandle, error) {
	b, e := exec.Command("xdotool", "getwindowfocus").Output()
	if e != nil {
		return "", errors.New("target_missing")
	}
	id := strings.TrimSpace(string(b))
	if n, e := strconv.ParseUint(id, 10, 32); e != nil || n <= 1 {
		return "", errors.New("target_missing")
	}
	return targetHandle(id), nil
}

// Preserve the previous text clipboard. If it advertises other MIME data,
// leave it alone. Unicode key synthesis loses CJK characters on X11 clients.
func snapshotClipboard(ctx context.Context, clip fyne.Clipboard) (string, error) {
	conn, e := xgb.NewConn()
	if e != nil {
		return "", e
	}
	defer conn.Close()
	atom, e := xproto.InternAtom(conn, false, 9, "CLIPBOARD").Reply()
	if e != nil {
		return "", e
	}
	owner, e := xproto.GetSelectionOwner(conn, atom.Atom).Reply()
	if e != nil {
		return "", e
	}
	if owner.Owner == 0 {
		return "", nil
	}
	formats, e := exec.CommandContext(ctx, "xclip", "-selection", "clipboard", "-out", "-target", "TARGETS").Output()
	if e != nil {
		return "", errors.New("clipboard_unavailable")
	}
	for _, mime := range strings.Fields(string(formats)) {
		switch mime {
		case "TARGETS", "TIMESTAMP", "MULTIPLE", "SAVE_TARGETS", "UTF8_STRING", "STRING", "TEXT", "COMPOUND_TEXT", "text/plain", "text/plain;charset=utf-8", "text/plain;charset=UTF-8":
		default:
			return "", errors.New("clipboard_has_nontext")
		}
	}
	return clip.Content(), nil
}
func insertTarget(h targetHandle, text string, clip fyne.Clipboard) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	previous, e := snapshotClipboard(ctx, clip)
	if e != nil {
		return e
	}
	now, e := focusedTarget()
	if e != nil || now != h {
		return errors.New("target_changed")
	}
	clip.SetContent(text)
	// X11 selection requests are served by the GUI loop after this callback.
	// Restore only if no newer clipboard content has appeared.
	time.AfterFunc(time.Second, func() {
		fyne.Do(func() {
			if clip.Content() == text {
				clip.SetContent(previous)
			}
		})
	})
	if e = exec.CommandContext(ctx, "xdotool", "key", "--window", string(h), "ctrl+v").Run(); e != nil {
		return errors.New("paste_failed")
	}
	return nil
}
func watchShortcuts(press func(bool)) (func(), error) {
	if os.Getenv("XDG_SESSION_TYPE") == "wayland" {
		return nil, errors.New("global dictation requires an X11 session")
	}
	if _, e := exec.LookPath("xdotool"); e != nil {
		return nil, errors.New("X11 text input requires xdotool")
	}
	conn, e := xgb.NewConn()
	if e != nil {
		return nil, e
	}
	setup := xproto.Setup(conn)
	screen := setup.DefaultScreen(conn)
	first := setup.MinKeycode
	count := uint8(setup.MaxKeycode - first + 1)
	mapping, e := xproto.GetKeyboardMapping(conn, first, count).Reply()
	if e != nil {
		conn.Close()
		return nil, e
	}
	codes := map[xproto.Keycode]bool{}
	for i, k := range mapping.Keysyms {
		if i%int(mapping.KeysymsPerKeycode) != 0 {
			continue
		}
		if k == 0x20 || k == 0xff1b {
			codes[first+xproto.Keycode(i/int(mapping.KeysymsPerKeycode))] = k == 0xff1b
		}
	}
	if len(codes) != 2 {
		conn.Close()
		return nil, errors.New("shortcut keys unavailable")
	}
	for code := range codes {
		for _, locks := range []uint16{0, xproto.ModMaskLock, xproto.ModMask2, xproto.ModMask2 | xproto.ModMaskLock} {
			if e = xproto.GrabKeyChecked(conn, false, screen.Root, xproto.ModMaskControl|xproto.ModMask1|locks, code, xproto.GrabModeAsync, xproto.GrabModeAsync).Check(); e != nil {
				conn.Close()
				return nil, errors.New("shortcut already in use")
			}
		}
	}
	go func() {
		for {
			event, e := conn.WaitForEvent()
			if e != nil || event == nil {
				return
			}
			if key, ok := event.(xproto.KeyReleaseEvent); ok {
				if cancel, ok := codes[key.Detail]; ok {
					press(cancel)
				}
			}
		}
	}()
	return conn.Close, nil
}
