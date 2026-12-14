"""Probe the actual packaged panel without taking screenshots, moving the pointer,
granting TCC permissions, opening the microphone or changing physical displays.
"""
import argparse
import hashlib
import importlib.util
import json
from pathlib import Path
import re
import sqlite3
import subprocess
import tempfile
import time

ROOT=Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location("lifecycle",ROOT/"scripts/test-mac-lifecycle.py")
life=importlib.util.module_from_spec(spec)
spec.loader.exec_module(life)

def text_state(pid, query):
    result=life.orca_ui("get-app-state","--app",f"pid:{pid}","--query",query,"--no-screenshot")
    return result["snapshot"]["treeText"]

def button(pid,label):
    match=re.search(r"(?m)^\s*(\d+) button "+re.escape(label)+r"(?:\s|$)",text_state(pid,label))
    return match.group(1) if match else None

def click(pid,label):
    index=life.wait(lambda:button(pid,label),"control-panel "+label)
    life.orca_ui("click","--app",f"pid:{pid}","--element-index",index,"--no-screenshot")

def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app",type=Path,default=ROOT/"out/v3-build/current.app")
    args=parser.parse_args()
    app=args.app.resolve()
    work=Path(tempfile.mkdtemp(prefix="indicator-",dir=ROOT/"out/v3-build"))
    probe=work/"probe"
    subprocess.run(["xcrun","clang","-fobjc-arc","-framework","Cocoa","-framework","CoreGraphics",
                    ROOT/"scripts/mac-indicator-probe.m",ROOT/"desktop/indicator_darwin.m",
                    ROOT/"desktop/microphone_darwin.m","-o",probe],check=True)
    report={"host_sha256":hashlib.sha256((app/"Contents/MacOS/SpeakSlow").read_bytes()).hexdigest(),
            "fixtures":json.loads(subprocess.check_output([probe])),
            "physical_microphone_capture_exercised":False,"physical_cross_display_motion_exercised":False,
            "actual_full_screen_space_exercised":False}
    long,_=life.fixtures(work)
    driver=life.build_quit_driver(work)
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    profile=work/"candidate"
    # A deliberately unreadable synthetic history row exercises an auxiliary
    # error during recognition. Nothing is written into an existing profile.
    snapshot=work/"legacy.snapshot"
    with sqlite3.connect(snapshot) as db:
        db.executescript("""
          CREATE TABLE transcriptions(id INTEGER PRIMARY KEY AUTOINCREMENT,text TEXT,raw_text TEXT,
            processed_text TEXT,confidence REAL,language TEXT,duration REAL,file_size INTEGER,audio_path TEXT,
            created_at DATETIME DEFAULT CURRENT_TIMESTAMP,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);
          CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);
          CREATE TABLE dictionary(id INTEGER PRIMARY KEY AUTOINCREMENT,original TEXT,replacement TEXT,
            category TEXT DEFAULT '',enabled INTEGER DEFAULT 1,created_at DATETIME DEFAULT CURRENT_TIMESTAMP);
          INSERT INTO transcriptions(text) VALUES(NULL);
          INSERT INTO settings(key,value) VALUES('mic_device_id','"v2-opaque-test-id"');
        """)
    subprocess.run([app/"Contents/MacOS/SpeakSlow","-profile",profile,"-import-copy",snapshot],check=True)
    def observe(pid):
        return json.loads(subprocess.check_output([probe,str(pid)]))
    idle=life.Instance(app,profile,[])
    try:
        msg="2.x 的裝置需重新選取"
        life.wait(lambda:re.search(r"(?m)^\s*\d+ text [^\n]*"+re.escape(msg),text_state(idle.pid,msg)),
                  "imported device selection is disclosed")
        life.wait(lambda:"Value: 原 2.x 麥克風（需重新選取）" in text_state(idle.pid,"輸入裝置"),
                  "device picker reflects unresolved imported selection")
        report["legacy_selection_disclosed"]=True
        report["idle"]=observe(idle.pid)
        assert report["idle"]["onscreen_panels"]==0
        idle.terminate(driver)
    finally:
        idle.cleanup()
    active=life.Instance(app,profile,[long])
    try:
        def visible():
            state=observe(active.pid)
            return state if state["onscreen_panels"]==1 and state["aligned_to_cursor_display"] else None
        report["working"]=life.wait(visible,"panel at bottom center of current display")
        assert not report["working"]["candidate_is_frontmost"], "background job activated the candidate"
        click(active.pid,"查看歷史")
        life.wait(lambda:re.search(r"(?m)^\s*\d+ text 歷史讀取失敗",text_state(active.pid,"歷史讀取失敗")),
                  "injected history error is visible")
        # Leave time for a complete cursor poll before checking both the
        # WindowServer readback and the real cancel button.
        time.sleep(.3)
        report["after_history_error"]=observe(active.pid)
        assert report["after_history_error"]["onscreen_panels"]==1
        click(active.pid,"取消目前工作")
        life.wait(lambda:re.search(r"(?m)^\s*\d+ text 已取消",text_state(active.pid,"已取消")),"cancelled state")
        report["after_cancel"]=observe(active.pid)
        assert report["after_cancel"]["onscreen_panels"]==0
        assert life.query(profile,"SELECT count(*) FROM recording_commits")==[(0,)]
        active.terminate(driver)
    finally:
        active.cleanup()
    report["history_error_left_cancel_available"]=True
    path=work/"results.json";path.write_text(json.dumps(report,indent=2)+"\n");print(path)

if __name__=="__main__":
    main()
