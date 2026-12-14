"""Exercise system key reservations and the packaged Mac shortcut controls on disposable profiles."""
import argparse
import hashlib
import importlib.util
import json
from pathlib import Path
import re
import sqlite3
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("lifecycle", ROOT / "scripts/test-mac-lifecycle.py")
life = importlib.util.module_from_spec(spec)
spec.loader.exec_module(life)

def import_profile(exe, work, name, key, enabled, extra_settings=None):
    snapshot = work / (name + ".snapshot")
    with sqlite3.connect(snapshot) as conn:
        conn.executescript("""
            CREATE TABLE transcriptions(id INTEGER PRIMARY KEY, text TEXT, raw_text TEXT,
              processed_text TEXT, audio_path TEXT, created_at DATETIME, updated_at DATETIME);
            CREATE TABLE dictionary(id INTEGER PRIMARY KEY, original TEXT, replacement TEXT,
              category TEXT, enabled INTEGER, created_at DATETIME);
            CREATE TABLE settings(key TEXT PRIMARY KEY, value TEXT, updated_at DATETIME);
        """)
        conn.executemany("INSERT INTO settings(key,value) VALUES (?,?)", [
            ("typeless_trigger", json.dumps(key)),
            ("hotkey_enabled", json.dumps({"typeless-recording": enabled, "copy-last": False, "show-window": True})),
        ])
        if extra_settings:
            conn.executemany("INSERT INTO settings(key,value) VALUES (?,?)",
                             ((k, json.dumps(v)) for k, v in extra_settings.items()))
    digest = hashlib.sha256(snapshot.read_bytes()).digest()
    profile = work / name
    subprocess.run([exe, "-profile", profile, "-import-copy", snapshot], check=True, capture_output=True)
    assert hashlib.sha256(snapshot.read_bytes()).digest() == digest
    return profile

def click_switch(pid):
    target = "pid:" + str(pid)
    state = life.orca_ui("get-app-state", "--app", target, "--query", "啟用錄音快捷鍵", "--no-screenshot")
    found = re.search(r"(?m)^\s*(\d+) (?:check ?box|switch|toggle button)[^\n]*啟用錄音快捷鍵", state["snapshot"]["treeText"])
    if not found:
        raise RuntimeError("shortcut control missing: " + state["snapshot"]["treeText"])
    life.orca_ui("click", "--app", target, "--element-index", found.group(1), "--no-screenshot")

def run(app, work):
    probe = work / "probe"
    subprocess.run(["xcrun", "clang", "-fobjc-arc", "-framework", "Cocoa", "-framework", "Carbon",
                    "-framework", "ApplicationServices", ROOT / "scripts/mac-shortcut-probe.m",
                    ROOT / "desktop/shortcut_darwin.m", ROOT / "desktop/accelerator_darwin.m", "-o", probe], check=True)
    result = json.loads(subprocess.check_output([probe], text=True))
    def available(key):
        code = subprocess.run([probe, key]).returncode
        assert code in (0, 2)
        return code == 0
    key = next(k for k in ("f8", "f9", "f10") if available(k))
    exe = app / "Contents/MacOS/SpeakSlow"
    owner = import_profile(exe, work, "owner", key, True)
    client = import_profile(exe, work, "client", key, False)
    driver = life.build_quit_driver(work)
    def check_saved(enabled):
        rows = life.query(client, "SELECT value FROM settings WHERE key='hotkey_enabled'")
        assert json.loads(rows[0][0]) == {"typeless-recording": enabled, "copy-last": False, "show-window": True}
    running = []
    def launch(profile, message):
        instance = life.Instance(app, profile, [])
        running.append(instance)
        life.wait(lambda: life.ui_status(instance.pid, message), "control panel " + message)
        return instance
    try:
        first = launch(owner, "就緒")
        assert not available(key)
        second = launch(client, "錄音快捷鍵已停用")
        click_switch(second.pid)
        life.wait(lambda: life.ui_status(second.pid, "無法註冊錄音快捷鍵"), "binding conflict")
        check_saved(False)
        first.terminate(driver)
        assert available(key)
        click_switch(second.pid)
        life.wait(lambda: life.ui_status(second.pid, "就緒"), "enabled control panel")
        assert not available(key)
        check_saved(True)
        second.terminate(driver)
        second = launch(client, "就緒")
        assert not available(key)
        with sqlite3.connect(client / "candidate.sqlite3") as db:
            db.execute("CREATE TRIGGER reject_key BEFORE UPDATE ON settings WHEN NEW.key='typeless_trigger' BEGIN SELECT RAISE(ABORT,'fixture'); END")
        click_switch(second.pid)
        life.wait(lambda: life.ui_status(second.pid, "快捷鍵設定儲存失敗"), "injected store failure")
        check_saved(True)
        assert not available(key)
        with sqlite3.connect(client / "candidate.sqlite3") as db:
            db.execute("DROP TRIGGER reject_key")
        click_switch(second.pid)
        life.wait(lambda: life.ui_status(second.pid, "錄音快捷鍵已停用"), "disabled control panel")
        check_saved(False)
        assert available(key)
        assert life.query(client, "SELECT count(*) FROM transcriptions") == [(0,)]
        second.terminate(driver)
    finally:
        for instance in running:
            instance.cleanup()
    result.update(imported_disabled=True, conflict_kept_preferences=True, enabled_after_owner_quit=True,
                  enabled_after_restart=True, sqlite_failure_kept_reservation=True, disabled_released_key=True,
                  unrelated_switches_preserved=True, history_rows=0, tested_key=key)
    return result

if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app", type=Path, required=True)
    args = parser.parse_args()
    assert any(p["id"] == "accessibility" and p["status"] == "granted"
               for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="shortcut-", dir=ROOT / "out/v3-build") as directory:
        print(json.dumps(run(args.app.resolve(), Path(directory)), indent=2))
