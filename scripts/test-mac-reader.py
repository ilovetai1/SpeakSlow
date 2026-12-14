"""Exercise macOS speech playback through the candidate control panel with synthetic text."""
import argparse
import hashlib
import importlib.util
import json
from pathlib import Path
import sqlite3
import subprocess
import tempfile
import time

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("retention", ROOT / "scripts/test-mac-audio-retention.py")
retention = importlib.util.module_from_spec(spec)
spec.loader.exec_module(retention)
life = retention.life


def seed(profile, text):
    with sqlite3.connect(profile / "candidate.sqlite3") as db:
        row = db.execute("INSERT INTO transcriptions(text,raw_text) VALUES(?,?)", (text, "合成原文")).lastrowid
        db.execute("INSERT INTO recording_commits(job_id,transcription_id) VALUES(?,?)", (f"fixture-{row}", row))


def run(app, work):
    driver = life.build_quit_driver(work)
    profile = work / "profile"
    profile.mkdir()
    with sqlite3.connect(profile / "candidate.sqlite3") as db:
        db.execute("CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)")
        db.execute("INSERT INTO settings(key,value) VALUES(?,?)",
                   ("hotkey_enabled", json.dumps({"typeless-recording": False, "copy-last": False})))
    live = life.Instance(app, profile, [])
    try:
        ui = retention.Controls(live)
        win = life.orca_ui("wait", "--app", ui.app, "--window-title", "SpeakSlow 3 · 語音輸入",
                           "--timeout", "15000")["windows"][0]
        ui.window = ["--window-id", str(win["id"])]
        ui.click("朗讀最新一筆")
        ui.shows("朗讀狀態", "沒有可朗讀的文字")
        long = "這是語音播放測試。" * 50
        seed(profile, long)
        ui.click("朗讀最新一筆")
        ui.shows("朗讀狀態", "朗讀中")
        ui.click("停止朗讀")
        ui.shows("朗讀狀態", "已停止朗讀")

        ui.click("朗讀最新一筆")
        ui.shows("朗讀狀態", "朗讀中")
        life.orca_ui("press-key", "--app", ui.app, *ui.window, "--key", "Escape", "--no-screenshot")
        ui.shows("朗讀狀態", "已停止朗讀")

        ui.click("朗讀最新一筆")
        ui.shows("朗讀狀態", "朗讀中")
        seed(profile, "完成。")
        start = time.monotonic()
        ui.click("朗讀最新一筆")
        ui.shows("朗讀狀態", "朗讀完畢")
        replacement_seconds = time.monotonic() - start
        seed(profile, long)
        ui.click("朗讀最新一筆")
        ui.shows("朗讀狀態", "朗讀中")
        live.terminate(driver)
        assert life.query(profile, "SELECT count(*) FROM transcriptions") == [(3,)]
        assert life.query(profile, "SELECT count(*) FROM recording_commits") == [(3,)]
        assert [s for s, in life.query(profile, "SELECT text FROM transcriptions ORDER BY id")] == [long, "完成。", long]
        return dict(host_sha256=hashlib.sha256(live.exe.read_bytes()).hexdigest(), empty_history=True,
                    native_start_seen=True, stopped_from_panel=True, replaced_long_with_short=True,
                    replacement_to_finish_observed_s=round(replacement_seconds, 3),
                    targeted_escape_stopped=True, quit_during_playback=True,
                    seeded_rows_and_receipts_preserved=3, physical_audio_observed=False)
    finally:
        live.cleanup()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app", type=Path, required=True)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="reader-", dir=ROOT / "out/v3-build") as tmp:
        print(json.dumps(run(args.app.resolve(), Path(tmp)), indent=2))
