"""Bridge the owned AppKit range contract to packaged correction review on an isolated database."""
import argparse
from hashlib import sha256
import importlib.util
import json
import os
from pathlib import Path
import re
import sqlite3
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("retention", ROOT / "scripts/test-mac-audio-retention.py")
retention = importlib.util.module_from_spec(spec)
spec.loader.exec_module(retention)
life = retention.life
SWITCH = "貼字後觀察改詞（最多 15 秒）"


def review(ui):
    ui.open("寫作設定", "SpeakSlow 3 · 寫作設定")
    tab = re.search(r"(?m)^\s*(\d+) (?:radio button|tab|button) [^\n]*審核改詞", ui.tree("審核改詞"))
    assert tab
    life.orca_ui("click", "--app", ui.app, *ui.window, "--element-index", tab.group(1), "--no-screenshot")


def setting(profile, key):
    rows = life.query(profile, "SELECT value FROM settings WHERE key=?", (key,))
    return json.loads(rows[0][0]) if rows else None


def test_settings(app, work, driver):
    empty = work / "empty"
    empty.mkdir()
    db = empty / "candidate.sqlite3"
    with sqlite3.connect(db) as c:
        c.execute("CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)")
        c.execute("INSERT INTO settings(key,value) VALUES(?,?)",
                  ("hotkey_enabled", '{"typeless-recording":false,"copy-last":false}'))
    live = retention.session.launch(app,empty,[])
    try:
        ui = retention.Controls(live)
        review(ui)
        assert "Value: 0" in ui.tree(SWITCH) and setting(empty,"local_correction_learning_enabled") is None
        ui.field("排除 App 清單", "com.fixture.excluded")
        ui.click(SWITCH, "checkbox")
        ui.shows("改詞審核狀態","已儲存觀察設定")
        assert setting(empty,"local_correction_learning_enabled") is True
        assert setting(empty,"context_app_denylist")==["com.fixture.excluded"]
        ui.field("排除 App 清單", "invalid bundle")
        ui.click("儲存排除清單")
        ui.shows("改詞審核狀態","觀察設定未儲存")
        assert setting(empty,"context_app_denylist")==["com.fixture.excluded"]
        with sqlite3.connect(db) as c:
            c.execute("CREATE TRIGGER fixture_stop BEFORE UPDATE ON settings WHEN OLD.key='local_correction_learning_enabled' BEGIN SELECT RAISE(ABORT,'fixture');END")
        ui.click(SWITCH, "checkbox")
        ui.shows("改詞審核狀態","本次已停止觀察")
        assert "Value: 0" in ui.tree(SWITCH) and setting(empty,"local_correction_learning_enabled") is True
        with sqlite3.connect(db) as c:
            c.execute("DROP TRIGGER fixture_stop")
        ui.click("儲存排除清單")
        ui.shows("改詞審核狀態","已儲存觀察設定")
        assert setting(empty,"local_correction_learning_enabled") is False
        live.terminate(driver)
    finally:
        live.cleanup()
    reopened = retention.session.launch(app,empty,[])
    try:
        ui=retention.Controls(reopened)
        review(ui)
        assert "Value: 0" in ui.tree(SWITCH) and "com.fixture.excluded" in ui.tree("排除 App 清單")
        reopened.terminate(driver)
    finally:
        reopened.cleanup()


def run(app, go, work):
    snapshot = work / "owned.snapshot"
    env = dict(os.environ,GOCACHE=str(ROOT/"out/go-cache"),GOMODCACHE=str(ROOT/"out/go-mod"),
               SPEAKSLOW_TEST_LEARNING_SNAPSHOT=str(snapshot))
    subprocess.run([go,"test","-count=1","-run","^TestOwnedAppKitCorrectionToSnapshot$","."],
                   env=env,cwd=ROOT/"desktop",check=True,capture_output=True)
    digest=sha256(snapshot.read_bytes()).hexdigest()
    driver=life.build_quit_driver(work)
    test_settings(app,work,driver)
    profile=work/"candidate"
    exe=app/"Contents/MacOS/SpeakSlow"
    subprocess.run([exe,"-profile",profile,"-import-copy",snapshot],check=True,capture_output=True)
    pending=setting(profile,"correction_learning_v1")["candidates"]
    assert len(pending)==1 and pending[0]["state"]=="pending" and pending[0]["original"]=="測試" and pending[0]["replacement"]=="驗證"
    assert life.query(profile,"SELECT count(*) FROM dictionary")==[(0,)]
    wav=work/"voice.wav"
    subprocess.run(["say","-v","Meijia (中文（台灣）)","-o",wav,"--data-format=LEI16@16000"],
                   input="今天要做語音測試，這是一個測試。".encode(),check=True)
    live=retention.session.launch(app,profile,[wav])
    try:
        sql="SELECT raw_text,text FROM transcriptions ORDER BY id"
        first=life.wait(lambda:life.query(profile,sql),"first unapproved file result")
        assert len(first)==1 and "測試" in first[0][1] and "驗證" not in first[0][1]
        ui=retention.Controls(live)
        review(ui)
        row=life.wait(lambda:re.search(r"(?m)^\s*(\d+) table row [^\n]*測試",ui.tree("測試")),"generated correction visible")
        life.orca_ui("click","--app",ui.app,*ui.window,"--element-index",row.group(1),"--no-screenshot")
        ui.click("套用至所有 App","checkbox")
        ui.click("核准")
        ui.shows("改詞審核狀態","已加入全域字典")
        live.terminate(driver)
    finally:
        live.cleanup()
    live=retention.session.launch(app,profile,[wav])
    try:
        rows=life.wait(lambda:(r if len(r:=life.query(profile,sql))==2 else None),"approved file result")
        assert rows[0][0]==rows[1][0] and rows[1][1]==rows[0][1].replace("測試","驗證")
        assert life.query(profile,"SELECT count(*) FROM recording_commits")==[(2,)]
        live.terminate(driver)
    finally:
        live.cleanup()
    assert sha256(snapshot.read_bytes()).hexdigest()==digest
    return dict(binary_sha256=sha256(exe.read_bytes()).hexdigest(), synthetic_owned_nstextview_ranges=True,
                cross_app_ax_observed=False, physical_microphone=False, approved_from_packaged_review=True,
                unmatched_until_approved=True, final_text_changed_only_after_approval=True, raw_identical=True,
                history_rows=2,receipts=2,default_off=True,invalid_exclusion_refused=True,
                failed_disable_visible_and_session_off=True,restarted_disable_and_exclusions_persisted=True,
                snapshot_unchanged=True)


if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app",type=Path,required=True)
    parser.add_argument("--go",type=Path,default=ROOT/"out/v3-tools/go/bin/go")
    args=parser.parse_args()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="observation-",dir=ROOT/"out/v3-build") as tmp:
        print(json.dumps(run(args.app.resolve(),args.go.resolve(),Path(tmp)),indent=2))
