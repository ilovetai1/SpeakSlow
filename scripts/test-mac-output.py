"""Check both output switches through Launch Services using only a synthetic v2 snapshot."""
import argparse
import importlib.util
import json
from pathlib import Path
import re
import sqlite3
import tempfile

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("shortcuts", ROOT/"scripts/test-mac-shortcuts.py")
shortcuts = importlib.util.module_from_spec(spec)
spec.loader.exec_module(shortcuts)
life = shortcuts.life
PASTE, ENTER = "輸入到目標欄位", "輸入後按 Enter 送出"

def toggle_state(pid, label):
    state = life.orca_ui("get-app-state", "--app", f"pid:{pid}", "--query", label, "--no-screenshot")
    match = re.search(r"(?m)^\s*(\d+) checkbox " + re.escape(label) + r", Value: ([01])",
                      state["snapshot"]["treeText"])
    if not match:
        raise RuntimeError("missing output switch: " + label)
    return match.group(1), match.group(2) == "1"

def click(pid, label):
    index, _ = toggle_state(pid, label)
    life.orca_ui("click", "--app", f"pid:{pid}", "--element-index", index, "--no-screenshot")

def run(app, work):
    profile = shortcuts.import_profile(app/"Contents/MacOS/SpeakSlow",work,"output","f8",False,
                                       {"paste_after_transcription":False,"auto_enter_after_paste":True})
    driver = life.build_quit_driver(work)
    def check(instance, paste, enter):
        assert toggle_state(instance.pid, PASTE)[1] is paste and toggle_state(instance.pid, ENTER)[1] is enter
        saved = dict(life.query(profile, "SELECT key,value FROM settings WHERE key IN ('auto_enter_after_paste','paste_after_transcription')"))
        assert {k:json.loads(v) for k,v in saved.items()} == {"paste_after_transcription":paste,"auto_enter_after_paste":enter}
    for first in (True,False):
        instance = life.Instance(app,profile,[])
        try:
            life.orca_ui("wait","--app",f"pid:{instance.pid}","--window-title","SpeakSlow 3 · 語音輸入","--timeout","15000")
            if first:
                check(instance, False, True)
                click(instance.pid, ENTER)
                check(instance, False, False)
                click(instance.pid, PASTE)
                check(instance, True, False)
                click(instance.pid, ENTER)
            check(instance, True, True)
            if not first:
                with sqlite3.connect(profile/"candidate.sqlite3") as db:
                    db.execute("CREATE TRIGGER reject_output BEFORE UPDATE ON settings WHEN NEW.key='auto_enter_after_paste' BEGIN SELECT RAISE(ABORT,'fixture'); END")
                click(instance.pid, ENTER)
                life.wait(lambda:life.ui_status(instance.pid,"設定儲存失敗"),"failed settings update feedback")
                check(instance, True, True)
            instance.terminate(driver)
        finally:
            instance.cleanup()
    assert life.query(profile,"SELECT count(*) FROM recording_commits")==[(0,)]
    return dict(imported_paste_off_enter_on=True, all_switch_combinations=True, persisted_after_relaunch=True,
                failed_write_preserved_switch=True, settings_changes_created_no_history=True,
                global_keys_posted_by_test=False)

if __name__ == "__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app",type=Path,required=True)
    args=parser.parse_args()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="output-",dir=ROOT/"out/v3-build") as work:
        print(json.dumps(run(args.app.resolve(),Path(work)),indent=2))
