"""Verify the packaged result panel, settings and session isolation using generated speech."""
import argparse
import importlib.util
import json
import re
from pathlib import Path
import sqlite3
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("life", ROOT / "scripts/test-mac-lifecycle.py")
life = importlib.util.module_from_spec(spec)
spec.loader.exec_module(life)

def state(pid, label):
    return life.orca_ui("get-app-state", "--app", f"pid:{pid}", "--query", label,
                        "--no-screenshot")["snapshot"]["treeText"]

def launch(app, profile, files):
    instance = life.Instance(app, profile, files)
    try:
        life.orca_ui("wait", "--app", f"pid:{instance.pid}", "--window-title", "SpeakSlow 3 · 語音輸入",
                     "--timeout", "15000")
        return instance
    except subprocess.CalledProcessError as error:
        instance.cleanup()
        raise RuntimeError(error.output) from error

def run(app, work):
    probe = work / "availability"
    subprocess.run(["xcrun","clang","-fobjc-arc","-framework","Cocoa","-framework","Carbon","-framework","ApplicationServices",
                    ROOT/"scripts/mac-shortcut-probe.m", ROOT/"desktop/shortcut_darwin.m",ROOT/"desktop/accelerator_darwin.m",
                    "-o",probe],check=True)
    def available(key):
        rc=subprocess.run([probe,key]).returncode
        assert rc in (0,2)
        return rc==0
    copy_key=next(k for k in ("CommandOrControl+Shift+F15","Alt+Shift+F16","Command+F17") if available(k))
    profile = work / "candidate"
    driver = life.build_quit_driver(work)
    live = launch(app, profile, [])
    try:
        life.wait(lambda: "本次辨識文字" in state(live.pid, "本次辨識文字"), "empty result panel")
        assert "disabled" in state(live.pid, "複製結果").lower()
        live.terminate(driver)
    finally:
        live.cleanup()
    # Seed only the disposable database created by the candidate itself.
    with sqlite3.connect(profile / "candidate.sqlite3") as conn:
        conn.execute("INSERT INTO transcriptions(text,raw_text) VALUES('舊的歷史測試資料','舊的歷史測試資料')")
        for setting, value in (("custom_hotkeys", {"copy-last":copy_key,"show-window":"F12"}),
                               ("hotkey_enabled", {"typeless-recording":False,"copy-last":False}),
                               ("enable_ai_optimization",False)):
            conn.execute("INSERT OR REPLACE INTO settings(key,value) VALUES(?,?)",(setting,json.dumps(value)))
    live = launch(app, profile, [])
    try:
        life.wait(lambda: life.ui_status(live.pid, "錄音快捷鍵已停用"), "imported recording control")
        assert "disabled" in state(live.pid, "複製結果").lower()
        assert "舊的歷史測試資料" not in state(live.pid, "本次辨識文字")
        assert available(copy_key)
        live.terminate(driver)
    finally:
        live.cleanup()
    with sqlite3.connect(profile / "candidate.sqlite3") as conn:
        conn.execute("UPDATE settings SET value=? WHERE key='hotkey_enabled'",
                     (json.dumps({"typeless-recording":False,"copy-last":True}),))
    wav = work / "synthetic.wav"
    subprocess.run(["say","-v","Eddy (中文（台灣）)","-o",wav,"--data-format=LEI16@16000","這是測試語音。"],check=True)
    live = launch(app, profile, [wav])
    try:
        life.wait(lambda: life.ui_status(live.pid,"音檔已存入歷史"), "synthetic audio in history")
        assert not available(copy_key)
        rows=life.query(profile,"SELECT text FROM transcriptions JOIN recording_commits ON id=transcription_id")
        assert len(rows)==1 and rows[0][0]
        expected=rows[0][0]
        life.wait(lambda: expected in state(live.pid, "本次辨識文字"), "actual result readback")
        assert "disabled" not in state(live.pid,"複製結果").lower()
        live.terminate(driver)
    finally:
        live.cleanup()
    live = launch(app, profile, [])
    try:
        life.wait(lambda: "本次辨識文字" in state(live.pid,"本次辨識文字"), "fresh session panel")
        assert not available(copy_key)
        assert expected not in state(live.pid,"本次辨識文字")
        assert "disabled" in state(live.pid,"複製結果").lower()
        assert life.query(profile,"SELECT count(*) FROM recording_commits")==[(1,)]
        live.terminate(driver)
    finally:
        live.cleanup()
    # The first queued input commits normally. The next one starts in the
    # same process and must clear the prior result before producing its own.
    long, short = life.fixtures(work)
    live = launch(app, profile, [short,long])
    try:
        life.wait(lambda: life.query(profile,"SELECT count(*) FROM recording_commits")==[(2,)], "first queued receipt")
        def running_long():
            files=(profile/"audio").glob("*.wav")
            return any(f.stat().st_size>short.stat().st_size+320044 for f in files)
        life.wait(running_long,"long synthetic recording persisted")
        assert "disabled" in state(live.pid,"複製結果").lower()
        target=f"pid:{live.pid}"
        control=re.search(r"(?m)^\s*(\d+) button 取消目前工作",state(live.pid,"取消目前工作"))
        assert control
        life.orca_ui("click","--app",target,"--element-index",control.group(1),"--no-screenshot")
        life.wait(lambda: life.ui_status(live.pid,"已取消"),"cancelled queue item")
        assert "disabled" in state(live.pid,"複製結果").lower()
        assert life.query(profile,"SELECT count(*) FROM recording_commits")==[(2,)]
        live.terminate(driver)
    finally:
        live.cleanup()
    assert available(copy_key)
    return dict(launch_services_file=True, panel_matched_saved_text=True, initial_file_receipts=1, cleared_for_next_file=True, cancel_produced_no_new_receipt=True,
                saved_custom_accelerator_reserved_on_launch=True, settings_sheet_exercised=False, independent_switches=True, empty_after_reopen=True,
                physical_keyboard_exercised=False, general_clipboard_written=False)

if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app",type=Path,required=True)
    args=parser.parse_args()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="result-panel-",dir=ROOT/"out/v3-build") as temp:
        print(json.dumps(run(args.app.resolve(), Path(temp)),indent=2))
