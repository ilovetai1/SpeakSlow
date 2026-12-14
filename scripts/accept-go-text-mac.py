"""Exercise the packaged Mac host, Speech, OpenCC and SQLite on synthesized input."""
import argparse
import hashlib
import json
import re
from pathlib import Path
import sqlite3
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app", type=Path, default=ROOT / "out/v3-build/current.app")
    args = parser.parse_args()
    host = (args.app / "Contents/MacOS/SpeakSlow").resolve()
    work = Path(tempfile.mkdtemp(prefix="text-", dir=ROOT / "out/v3-build"))
    source, profile = work / "v2.snapshot", work / "candidate"
    with sqlite3.connect(source) as db:
        db.executescript("""
          CREATE TABLE transcriptions(id INTEGER PRIMARY KEY AUTOINCREMENT, text TEXT NOT NULL,
            raw_text TEXT, processed_text TEXT, confidence REAL, language TEXT, duration REAL,
            file_size INTEGER, audio_path TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
            updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);
          CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);
          CREATE TABLE dictionary(id INTEGER PRIMARY KEY AUTOINCREMENT,original TEXT,replacement TEXT,
            category TEXT DEFAULT '',enabled INTEGER DEFAULT 1,created_at DATETIME DEFAULT CURRENT_TIMESTAMP);
          INSERT INTO dictionary(original,replacement) VALUES('自定義','⭐'),('帳戶','☑');
        """)
        db.execute("INSERT INTO settings(key,value) VALUES('custom_emojis',?)",
                   (json.dumps({"微笑":"自定义"}),))
    def invoke(*flags):
        subprocess.run([host, "-profile", profile, *flags], check=True, capture_output=True)
    invoke("-import-copy", source)
    candidate = profile / "candidate.sqlite3"
    cases = [
        ("Eddy", "微笑表情。今天測試語音輸入。", None),
        ("Meijia", "請加上一個微笑表情符號。", "155"),
        ("Flo", "請加上一個微笑表情符號。", "155"),
        ("Eddy", "請加上一個微笑表情符號。", "155"),
    ]
    samples = []
    for n,(voice,phrase,rate) in enumerate(cases,1):
        wav = work / f"case-{n}.wav"
        pace = ["-r",rate] if rate else []
        subprocess.run(["say","-v",voice+" (中文（台灣）)",*pace,"-o",wav,
                        "--data-format=LEI16@16000",phrase],check=True)
        invoke("-transcribe",wav)
        with sqlite3.connect(candidate) as db:
            count = db.execute("SELECT count(*) FROM transcriptions JOIN recording_commits ON id=transcription_id").fetchone()[0]
            row,raw,final = db.execute("SELECT id,raw_text,text FROM transcriptions ORDER BY id DESC LIMIT 1").fetchone()
        assert count == n and row == n
        matched_trigger = re.search(r"微笑[。，、！？\s]{0,3}的?(?:[表錶]情符號|[表錶]情|符號|emoji)", raw, re.I) is not None
        assert matched_trigger == ("⭐" in final)
        samples.append({"sample":n,"voice":voice,"committed_rows":count,"trigger_recognized":matched_trigger,
                        "replaced":"⭐" in final,"raw_distinct":raw!=final})
    # Retry one matched sample under a changed alias; the saved recognition and
    # row identity survive. File-mode accounting orthography precedes dictionary.
    matched = [s for s in samples if s["replaced"] and s["raw_distinct"]]
    assert matched, "ASR did not produce a replaceable trigger"
    row = matched[0]["sample"]
    with sqlite3.connect(candidate) as db:
        db.execute("UPDATE settings SET value=? WHERE key='custom_emojis'",(json.dumps({"微笑":"账户"}),))
    invoke("-retry-id", str(row))
    with sqlite3.connect(candidate) as db:
        final = db.execute("SELECT text FROM transcriptions WHERE id=?",(row,)).fetchone()[0]
        receipts = db.execute("SELECT count(*) FROM recording_commits").fetchone()[0]
        count = db.execute("SELECT count(*) FROM transcriptions").fetchone()[0]
    assert "☑" in final and receipts == count == len(cases)
    report = {"host_sha256":hashlib.sha256(host.read_bytes()).hexdigest(),"samples":samples,
              "retry_updated_same_row":True,"receipts":receipts}
    path = work / "results.json"
    path.write_text(json.dumps(report,indent=2)+"\n")
    print(path)
    print(f"matched_and_replaced={len(matched)}/{len(cases)} retry_same_row=true")

if __name__=="__main__":
    main()
