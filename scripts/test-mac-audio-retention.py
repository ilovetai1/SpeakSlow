"""Test recording expiry and opt-in missing-media import through disposable macOS profiles."""

import argparse
from hashlib import sha256
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import sqlite3
import subprocess
import tempfile
import time

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("session", ROOT / "scripts/test-mac-session-result.py")
session = importlib.util.module_from_spec(spec)
spec.loader.exec_module(session)
life = session.life


class Controls:
    def __init__(self, instance):
        self.app = f"pid:{instance.pid}"
        self.window = []

    def tree(self, label):
        data = life.orca_ui(
            "get-app-state", "--app", self.app, *self.window, "--query", label, "--no-screenshot"
        )
        return data["snapshot"]["treeText"]

    def index(self, label, kind):
        m = re.search(
            r"(?m)^\s*(\d+) " + kind + r"(?: \(settable\))? " + re.escape(label) + r"(?:[,\s]|$)",
            self.tree(label),
        )
        if not m:
            raise RuntimeError("missing control " + label)
        return m.group(1)

    def click(self, label, kind="button"):
        life.orca_ui(
            "click",
            "--app",
            self.app,
            *self.window,
            "--element-index",
            self.index(label, kind),
            "--no-screenshot",
        )

    def field(self, label, value):
        life.orca_ui(
            "set-value",
            "--app",
            self.app,
            *self.window,
            "--element-index",
            self.index(label, "(?:text field|text entry area)"),
            "--value",
            str(value),
            "--no-screenshot",
        )

    def open(self, label, title):
        self.window = []
        main = life.orca_ui(
            "wait", "--app", self.app, "--window-title", "SpeakSlow 3 · 語音輸入", "--timeout", "10000"
        )["windows"][0]
        self.window = ["--window-id", str(main["id"])]
        self.click(label)
        win = life.orca_ui("wait", "--app", self.app, "--window-title", title, "--timeout", "10000")[
            "windows"
        ][0]
        self.window = ["--window-id", str(win["id"])]

    def shows(self, label, text):
        life.wait(lambda: text in self.tree(label), "expected " + label)


def run(app, work):
    profile = work / "active"
    profile.mkdir()
    with sqlite3.connect(profile / "candidate.sqlite3") as c:
        c.execute(
            "CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)"
        )
        c.executemany(
            "INSERT INTO settings(key,value) VALUES(?,?)",
            [
                (k, json.dumps(v))
                for k, v in {
                    "save_audio": True,
                    "audio_retention_days": 0,
                    "hotkey_enabled": {"typeless-recording": False, "copy-last": False},
                }.items()
            ],
        )
    wav = work / "synthetic.wav"
    subprocess.run(
        ["say", "-v", "Meijia (中文（台灣）)", "-o", wav, "--data-format=LEI16@16000"],
        input="這是一段保存期限的合成測試。".encode(),
        check=True,
    )
    exe = app / "Contents/MacOS/SpeakSlow"
    for _ in range(2):
        subprocess.run([exe, "-profile", profile, "-transcribe", wav], check=True, capture_output=True)
    media = life.query(profile, "SELECT audio_path FROM transcriptions ORDER BY id")
    old, fresh = (Path(row[0]) for row in media)
    with sqlite3.connect(profile / "candidate.sqlite3") as c:
        c.execute("UPDATE transcriptions SET text='過期測試定稿' WHERE id=1")
    initial = life.query(
        profile,
        "SELECT id,text,raw_text,processed_text,audio_path,file_size,duration,created_at,updated_at FROM transcriptions ORDER BY id",
    )
    assert len(initial) == 2 and initial[0][2]
    aged = time.time() - 8 * 86400
    os.utime(old, (aged, aged))
    digest = sha256(fresh.read_bytes()).digest()
    # A v2 crash can leave this PCM alongside a committed receipt. Preserve a
    # synthetic payload so the later snapshot can reproduce the same boundary.
    rescue = work / "recovery"
    rescue.mkdir()
    pcm = rescue / ".recovery.pcm"
    pcm.write_bytes(old.read_bytes()[44:])
    pcm_digest = sha256(pcm.read_bytes()).digest()
    driver = life.build_quit_driver(work)
    live = session.launch(app, profile, [])
    try:
        ui = Controls(live)
        ui.open("查看歷史", "SpeakSlow 3 · 歷史")
        assert old.is_file()
        ui.click("7 天", "radio button")
        ui.shows("保存期限狀態", "已儲存")
        assert (
            life.query(profile, "SELECT value FROM settings WHERE key='audio_retention_days'") == [("7",)]
            and old.is_file()
        )
        with sqlite3.connect(profile / "candidate.sqlite3") as c:
            c.execute("""CREATE TRIGGER reject_retention BEFORE UPDATE ON settings
                WHEN OLD.key='audio_retention_days' BEGIN SELECT RAISE(ABORT,'fixture'); END""")
        ui.click("永久", "radio button")
        ui.shows("保存期限狀態", "期限儲存失敗")
        for label, value in [("7 天", 1), ("永久", 0)]:
            assert re.search(r"radio button " + label + r", Value: " + str(value), ui.tree(label))
        assert life.query(profile, "SELECT value FROM settings WHERE key='audio_retention_days'") == [("7",)]
        with sqlite3.connect(profile / "candidate.sqlite3") as c:
            c.execute("DROP TRIGGER reject_retention")
        live.terminate(driver)
    finally:
        live.cleanup()
    live = session.launch(app, profile, [])
    try:
        ui = Controls(live)
        ui.open("查看歷史", "SpeakSlow 3 · 歷史")
        ui.shows("保存期限狀態", "已清理 1 個到期音檔")
        idx = life.wait(
            lambda: re.search(r"(?m)^\s*(\d+) table row [^\n]*過期測試定稿", ui.tree("過期測試定稿")),
            "expired row",
        ).group(1)
        life.orca_ui("click", "--app", ui.app, *ui.window, "--element-index", idx, "--no-screenshot")
        ui.shows("歷史狀態", "錄音檔已不存在")
        assert "disabled" in ui.tree("播放錄音").lower() and "disabled" in ui.tree("重新辨識").lower()
        ui.shows("歷史文字", "過期測試定稿")
        ui.click("辨識原文", "(?:toggle )?button")
        ui.shows("歷史文字", initial[0][2])
        assert not old.exists() and sha256(fresh.read_bytes()).digest() == digest
        assert (
            life.query(
                profile,
                "SELECT id,text,raw_text,processed_text,audio_path,file_size,duration,created_at,updated_at FROM transcriptions ORDER BY id",
            )
            == initial
        )
        assert life.query(profile, "SELECT count(*) FROM recording_commits") == [(2,)]
        snap = work / "expired.snapshot"
        with sqlite3.connect(profile / "candidate.sqlite3") as c:
            c.execute("VACUUM INTO ?", (str(snap),))
        snap_digest = sha256(snap.read_bytes()).digest()
        copies = work / "copies"
        copies.mkdir()
        shutil.copyfile(fresh, copies / fresh.name)
        dest = work / "imported"
        ui.open("資料匯入", "SpeakSlow 3 · 資料匯入")
        ui.field("歷史快照", snap)
        ui.field("音檔複本", copies)
        ui.field("目的資料夾", dest)
        ui.click("匯入複本")
        ui.shows("資料匯入狀態", "找不到")
        assert not dest.exists()
        ui.click("缺少音檔複本時，仍匯入該筆文字", "checkbox")
        ui.click("匯入複本")
        ui.shows("資料匯入狀態", "1 筆缺少音檔，已保留文字")
        assert life.query(dest, "SELECT text,raw_text,audio_path FROM transcriptions WHERE id=1") == [
            (initial[0][1], initial[0][2], None)
        ]
        saved = Path(life.query(dest, "SELECT audio_path FROM transcriptions WHERE id=2")[0][0])
        assert saved.parent == dest / "imported-audio" and sha256(saved.read_bytes()).digest() == digest
        assert (
            sha256(snap.read_bytes()).digest() == snap_digest
            and sha256((copies / fresh.name).read_bytes()).digest() == digest
        )
        assert life.query(dest, "SELECT count(*) FROM recording_commits") == [(2,)]
        # A new submission must require its own opt-in, even in the same window.
        next_dest = work / "next-import"
        ui.field("目的資料夾", next_dest)
        ui.click("匯入複本")
        ui.shows("資料匯入狀態", "找不到")
        assert not next_dest.exists()

        legacy = work / "legacy.snapshot"
        shutil.copyfile(snap, legacy)
        job_id = "legacy-" + "b" * 64
        with sqlite3.connect(legacy) as c:
            c.execute("UPDATE recording_commits SET job_id=? WHERE transcription_id=1", (job_id,))
            c.execute("UPDATE transcriptions SET audio_path=? WHERE id=1", (f"/original/audio/rec_{job_id}.wav",))
        legacy_digest = sha256(legacy.read_bytes()).digest()
        ui.click("缺少音檔複本時，仍匯入該筆文字", "checkbox")
        ui.field("歷史快照", legacy)
        ui.click("匯入複本")
        ui.shows("資料匯入狀態", "找不到")
        assert not next_dest.exists()
        ui.field("中斷錄音複本", rescue)
        ui.click("缺少音檔複本時，仍匯入該筆文字", "checkbox")
        ui.click("匯入複本")
        ui.shows("資料匯入狀態", "無法確認舊 PCM 是否重複")
        assert not next_dest.exists()
        ui.click("匯入複本")
        ui.shows("資料匯入狀態", "找不到")
        assert not next_dest.exists()
        # Keep the original PCM in place, use an empty rescue directory for retry.
        empty = work / "no-rescue"
        empty.mkdir()
        ui.field("中斷錄音複本", empty)
        ui.click("缺少音檔複本時，仍匯入該筆文字", "checkbox")
        ui.click("匯入複本")
        ui.shows("資料匯入狀態", "1 筆缺少音檔，已保留文字")
        assert life.query(next_dest, "SELECT count(*) FROM transcriptions") == [(2,)]
        assert life.query(next_dest, "SELECT count(*) FROM recording_commits") == [(2,)]
        assert sha256(legacy.read_bytes()).digest() == legacy_digest
        assert sha256(pcm.read_bytes()).digest() == pcm_digest
        live.terminate(driver)
    finally:
        live.cleanup()
    return dict(
        real_synthetic_transcriptions=2,
        setting_changed_via_history=True,
        failed_setting_write_restored_visible_and_stored_policy=True,
        old_recording_existed_until_relaunch=True,
        expired_files=1,
        fresh_wav_unchanged=True,
        original_history_columns_preserved=True,
        original_receipts=2,
        missing_playback_disabled=True,
        strict_import_refused=True,
        opt_in_missing_rows=1,
        copied_wav_count=1,
        imported_receipts=2,
        strict_after_snapshot_change=True,
        strict_after_success=True,
        strict_after_failed_opt_in=True,
        ambiguous_legacy_pcm_refused=True,
        retry_without_legacy_pcm_rows=2,
        retry_without_legacy_pcm_receipts=2,
        legacy_snapshot_and_pcm_unchanged=True,
        fixture_snapshot_unchanged=True,
    )


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app", type=Path, required=True)
    app = parser.parse_args().app.resolve()
    assert any(
        p["id"] == "accessibility" and p["status"] == "granted"
        for p in life.orca_ui("permissions")["permissions"]
    )
    with tempfile.TemporaryDirectory(prefix="retention-", dir=ROOT / "out/v3-build") as tmp:
        print(json.dumps(run(app, Path(tmp)), indent=2))
