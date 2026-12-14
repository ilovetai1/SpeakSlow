"""Compare startup expiry in the pinned 2.1.1 bundle and a Go candidate on fresh fixtures."""

import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import signal
import sqlite3
import subprocess
import tempfile
import time
import uuid
import wave

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("paired", ROOT / "scripts/measure-mac-receiver.py")
paired = importlib.util.module_from_spec(spec)
spec.loader.exec_module(paired)


def rows(db):
    return paired.sql(
        db,
        "SELECT id,text,raw_text,processed_text,audio_path,file_size,duration,created_at,updated_at FROM transcriptions ORDER BY id",
    )


def close_fixture(live, driver, work):
    if live.db.parent.parent != work or not live.matches(live.pid):
        raise RuntimeError("isolated host identity changed")
    subprocess.run([driver, str(live.pid), live.exe, paired.IDS[live.version]], timeout=12, check=False)
    for method, sig, seconds in [("normal", None, 6), ("term", signal.SIGTERM, 3), ("kill", signal.SIGKILL, 3)]:
        if sig and live.matches(live.pid):
            os.kill(live.pid, sig)
        deadline = time.monotonic() + seconds
        while time.monotonic() < deadline:
            if not live.matches(live.pid):
                return method
            time.sleep(0.1)
    raise RuntimeError("isolated host did not exit")


def run(app, work):
    apps = {"v2": Path("/Applications/SpeakSlow.app"), "v3": app}
    hosts = {v: paired.identify(a, v) for v, a in apps.items()}
    driver = work / "quit"
    src = work / "quit.swift"
    src.write_text("""import AppKit
let args = CommandLine.arguments
guard args.count == 4, let pid = Int32(args[1]),
      let app = NSRunningApplication(processIdentifier: pid),
      app.executableURL?.resolvingSymlinksInPath().path == args[2],
      app.bundleIdentifier == args[3], !app.isTerminated else { exit(1) }
let deadline = Date().addingTimeInterval(5)
while !app.isFinishedLaunching && Date() < deadline {
    RunLoop.current.run(until: Date().addingTimeInterval(0.1))
}
guard app.terminate() else { exit(1) }
""")
    paired.checked(
        ["xcrun", "swiftc", "-O", "-module-cache-path", ROOT / "out/v3-build/swift-cache", src, "-o", driver]
    )
    ages = [2, 8, 29, 31, 89, 91]
    result = {
        "source": "synthetic_saved_wavs",
        "age_days": ages,
        "apps": {v: meta for v, (_, meta) in hosts.items()},
        "cases": [],
    }
    for idx, setting in enumerate((None, 7, 90, 0)):
        expected = 30 if setting is None else setting
        keep = [age for age in ages if expected == 0 or age < expected]
        for version in ("v2", "v3") if idx % 2 == 0 else ("v3", "v2"):
            profile = work / f"{version}-{idx}"
            db = profile / paired.DB_NAMES[version]
            settings = paired.seed(db, False)
            if setting is not None:
                settings["audio_retention_days"] = setting
            audio = profile / "audio"
            audio.mkdir()
            paths = []
            with sqlite3.connect(db) as conn:
                conn.executescript("""
                  CREATE TABLE transcriptions(id INTEGER PRIMARY KEY AUTOINCREMENT,text TEXT NOT NULL,
                    raw_text TEXT,processed_text TEXT,confidence REAL,language TEXT,duration REAL,
                    file_size INTEGER,audio_path TEXT,created_at DATETIME DEFAULT CURRENT_TIMESTAMP,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);
                  CREATE TABLE recording_commits(job_id TEXT PRIMARY KEY,transcription_id INTEGER NOT NULL);
                """)
                if setting is not None:
                    conn.execute(
                        "INSERT INTO settings(key,value) VALUES('audio_retention_days',?)",
                        (json.dumps(setting),),
                    )
                for i, age in enumerate(ages, 1):
                    job = uuid.uuid4()
                    stem = f"rec_{job}" if version == "v2" else job.hex
                    path = audio / (stem + ".wav")
                    with wave.open(str(path), "wb") as wav:
                        wav.setparams((1, 2, 16000, 0, "NONE", "not compressed"))
                        wav.writeframes(bytes(48000))
                    stamp = time.time() - age * 86400
                    os.utime(path, (stamp, stamp))
                    paths.append(path)
                    conn.execute(
                        "INSERT INTO transcriptions(id,text,raw_text,processed_text,duration,file_size,audio_path) VALUES(?,?,?,?,?,?,?)",
                        (i, "測試定稿", "測試原文", "舊定稿", 1.5, path.stat().st_size, str(path)),
                    )
                    conn.execute(
                        "INSERT INTO recording_commits VALUES(?,?)",
                        (str(job) if version == "v2" else job.hex, i),
                    )
            initial = rows(db)
            receipts = paired.sql(db, "SELECT * FROM recording_commits ORDER BY transcription_id")
            hashes = {p: hashlib.sha256(p.read_bytes()).digest() for p in paths}
            live = paired.Host(apps[version], hosts[version][0], profile, version)
            try:
                paired.until(live.attached, "test host did not open its own database")
                paired.until(lambda: paired.conditions_match(db, settings), "test settings differ")
                if expected:
                    paired.until(
                        lambda: all(not p.exists() for age, p in zip(ages, paths) if age > expected),
                        "expired files remained",
                        20,
                    )
                else:
                    # No removal event exists for this setting; observe through normal Quit.
                    time.sleep(1)
            finally:
                exit_method = close_fixture(live, driver, work)
            kept = [age for age, p in zip(ages, paths) if p.exists()]
            assert kept == keep and all(
                hashlib.sha256(p.read_bytes()).digest() == hashes[p] for p in paths if p.exists()
            )
            assert (
                rows(db) == initial
                and paired.sql(db, "SELECT * FROM recording_commits ORDER BY transcription_id") == receipts
            )
            result["cases"].append(
                dict(
                    version=version,
                    stored_days=setting,
                    effective_days=expected,
                    retained_age_days=kept,
                    expired_files=len(ages) - len(kept),
                    history_rows=6,
                    receipts=6,
                    exit_method=exit_method,
                    history_columns_and_remaining_media_unchanged=True,
                )
            )
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app", type=Path, required=True)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="retention-pairs-", dir=ROOT / "out/v3-build") as tmp:
        print(json.dumps(run(args.app.resolve(), Path(tmp)), indent=2))
