"""Exercise mixed file outcomes via Launch Services using disposable synthetic audio."""
import argparse
from hashlib import sha256
import importlib.util
import json
from pathlib import Path
import sqlite3
import tempfile
import wave

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("life", ROOT / "scripts/test-mac-lifecycle.py")
life = importlib.util.module_from_spec(spec)
spec.loader.exec_module(life)


def run(app, work, old, trailing_byte):
    long, short = life.fixtures(work)
    bad = work / "incomplete.wav"
    bad.write_bytes(short.read_bytes()[:48])
    source_hash = sha256(short.read_bytes()).digest()
    profile = work / "profile"
    profile.mkdir()
    with sqlite3.connect(profile / "candidate.sqlite3") as c:
        c.execute("CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)")
        c.executemany("INSERT INTO settings(key,value) VALUES(?,?)", [
            ("hotkey_enabled", '{"typeless-recording":false,"copy-last":false}'),
            ("enable_ai_optimization", "false"), ("save_audio", "true")])
    driver = life.build_quit_driver(work)
    live = life.Instance(app, profile, [long, bad, short])
    counts = "SELECT (SELECT count(*) FROM transcriptions),(SELECT count(*) FROM recording_commits)"
    try:
        pending, _ = life.capture_state(app, profile, short, live)
        # Truncate only our freshly generated, currently open source after capture has begun.
        cut = pending.stat().st_size + 8 * 1024 * 1024 + 1 if trailing_byte else 44
        assert cut < long.stat().st_size
        with long.open("r+b") as f:
            f.truncate(cut)
        with wave.open(str(short)) as wav:
            size = wav.getnframes() * 2 + 44
        life.wait(lambda: life.query(profile, "SELECT id FROM transcriptions WHERE file_size=?", (size,)),
                  "last intact queued file committed")
        history, receipts = life.query(profile, counts)[0]
        partial_commit = life.query(profile, """SELECT t.file_size FROM transcriptions t
            JOIN recording_commits c ON t.id=c.transcription_id WHERE c.job_id=? AND length(t.raw_text)>0""",
                                    (pending.stem,))
        report = dict(host_sha256=sha256(live.exe.read_bytes()).hexdigest(),
                      rows_before_restart=history, receipts_before_restart=receipts,
                      premature_source_transcribed=bool(partial_commit),
                      premature_transcription_pcm_bytes=partial_commit[0][0] - 44 if partial_commit else 0,
                      intact_source_pcm_bytes=size - 44,
                      short_source_unchanged=sha256(short.read_bytes()).digest() == source_hash)
        assert report["short_source_unchanged"]
        if old:
            live.terminate(driver)
            return report
        assert not partial_commit and history == receipts == 1
        assert life.query(profile, "SELECT count(*) FROM transcriptions WHERE length(raw_text)>0") == [(1,)]
        life.wait(lambda: life.ui_status(live.pid, "音檔已存入歷史 1/3"), "mixed batch receipt summary")
        life.assert_queue_results(live.pid, [(long.name, "WAV 檔案不完整"), (bad.name, "WAV 檔案不完整"),
                                             (short.name, "音檔已存入歷史")])
        with wave.open(str(pending)) as wav:
            frames = wav.getnframes()
        assert 160000 <= frames < 1800 * 16000 and pending.stat().st_size == 44 + 2 * frames
        if trailing_byte:
            assert pending.stat().st_size == cut - 1
            with long.open("rb") as source, pending.open("rb") as recovered:
                source.seek(44)
                recovered.seek(44)
                while block := recovered.read(65536):
                    assert source.read(len(block)) == block
                assert len(source.read(2)) == 1
        live.terminate(driver)
    finally:
        live.cleanup()
    for _ in range(2):
        reopened = life.Instance(app, profile, [])
        try:
            assert life.query(profile, counts) == [(2, 2)]
            assert life.query(profile, "SELECT count(*) FROM transcriptions WHERE audio_path=? AND raw_text='' AND file_size=?",
                              (str(pending), 44+2*frames)) == [(1,)]
            reopened.terminate(driver)
        finally:
            reopened.cleanup()
    return dict(**report, visible_failed_rows=2, visible_success_rows=1,
                trailing_incomplete_byte=trailing_byte,
                recovered_pcm_bytes=2*frames, rows_after_two_restarts=2, receipts_after_two_restarts=2)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app", type=Path, required=True)
    parser.add_argument("--observe-previous", action="store_true", help="record earlier candidate receipt counts")
    parser.add_argument("--trailing-byte", action="store_true", help="leave half a PCM16 frame after a complete prefix")
    args = parser.parse_args()
    assert any(p["id"] == "accessibility" and p["status"] == "granted"
               for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="queue-", dir=ROOT / "out/v3-build") as tmp:
        print(json.dumps(run(args.app.resolve(), Path(tmp), args.observe_previous, args.trailing_byte), indent=2))
