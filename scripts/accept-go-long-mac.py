"""Run 1,800 seconds of generated audio through the actual file-entry candidate.

Sampling covers the Go process tree and reports shared services separately.
This accelerated workload measures neither physical capture nor field delivery.
"""
import argparse
from pathlib import Path
import hashlib
import importlib.util
import json
import re
import sqlite3
import subprocess
import tempfile
import time
import wave

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("mac_usage", ROOT / "scripts/measure-mac-go-idle.py")
usage = importlib.util.module_from_spec(spec)
spec.loader.exec_module(usage)

def pcm_digest(path):
    digest = hashlib.sha256()
    with wave.open(str(path)) as audio:
        assert (audio.getnchannels(), audio.getsampwidth(), audio.getframerate()) == (1, 2, 16000)
        assert audio.getnframes() == 1800 * 16000
        while chunk := audio.readframes(32768):
            digest.update(chunk)
    return digest.hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app", type=Path, default=ROOT/"out/v3-build/current.app")
    parser.add_argument("--report", type=Path, help="write measurements to a new JSON file at this path")
    args = parser.parse_args()
    app = args.app.resolve()
    work = Path(tempfile.mkdtemp(prefix="long-",dir=ROOT/"out/v3-build"))
    host = app/"Contents/MacOS/SpeakSlow"
    phrases = {}
    for second,phrase in [(0,"第一段測試"),(900,"中間的測試"),(1790,"最後一段測試")]:
        out = work / f"tts-{second}.wav"
        subprocess.run(["say","-v","Eddy (中文（台灣）)","-o",out,"--data-format=LEI16@16000",phrase],check=True)
        with wave.open(str(out)) as f:
            assert f.getframerate()==16000 and f.getnframes()>1600
            phrases[second]=f.readframes(f.getnframes())
    wav=work/"synthetic.wav"
    with wave.open(str(wav),"wb") as f:
        f.setnchannels(1);f.setsampwidth(2);f.setframerate(16000)
        pending=b""
        for i in range(1800):
            if i in phrases: pending=phrases[i]
            f.writeframesraw(pending[:32000].ljust(32000,b"\0"));pending=pending[32000:]
    source_pcm = pcm_digest(wav)
    results=[]
    for save in (True,False):
        profile=work/("keep" if save else "discard");profile.mkdir()
        # Populate only the candidate settings in a new synthetic DB.
        with sqlite3.connect(profile/"candidate.sqlite3") as db:
            db.execute("CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)")
            db.execute("INSERT INTO settings(key,value) VALUES('save_audio',?)",("true" if save else "false",))
        start=time.monotonic();proc=subprocess.Popen([host,"-profile",profile,"-transcribe",wav],stdout=subprocess.PIPE,stderr=subprocess.PIPE,text=True)
        samples=[]
        try:
            while proc.poll() is None:
                samples.append(usage.snapshot(proc.pid))
                if time.monotonic()-start>600: raise TimeoutError("long ASR exceeded ten minutes")
                time.sleep(.5)
            out,_=proc.communicate()
            if proc.returncode:raise RuntimeError("native ASR failed; inspect staged WAV and recovery state")
        finally:
            if proc.poll() is None:proc.kill();proc.wait()
        counters = re.fullmatch(r"history_committed=true pcm_bytes=57600000 elapsed_ms=[0-9]+ eof_to_commit_us=[0-9]+", out.strip())
        if not counters:
            raise RuntimeError("unexpected host metrics for the 1,800-second synthetic file")
        with sqlite3.connect(profile/"candidate.sqlite3") as db:
            rows=db.execute("SELECT raw_text,duration,file_size,audio_path FROM transcriptions JOIN recording_commits ON transcription_id=id").fetchall()
            totals = db.execute("SELECT (SELECT count(*) FROM transcriptions),"
                                "(SELECT count(*) FROM recording_commits)").fetchone()
            assert totals == (1, 1) and len(rows) == 1
            raw,duration,size,path=rows[0];assert duration==1800 and size==57600044 and bool(path)==save and raw.strip()
            retained = list((profile/"audio").glob("*.wav"))
            assert len(retained) == int(save)
            saved_pcm = None
            if save:
                assert retained == [Path(path)] and retained[0].stat().st_size == size
                saved_pcm = pcm_digest(retained[0])
                assert saved_pcm == source_pcm
        results.append({"save_audio":save,"duration_s":duration,"characters":len(raw),"rows":totals[0],"receipts":totals[1],
            "retained_wavs":len(retained),"saved_pcm_sha256":saved_pcm,
            "literal_markers":[word in raw for word in ("第一段測試","中間的測試","最後一段測試")],
            "wall_s":time.monotonic()-start,"host_counters":counters.group(),"samples":samples})
    report = args.report or work / "long.json"
    with report.open("x", encoding="utf-8") as output:
        json.dump({"source_pcm_sha256": source_pcm, "binary_sha256": hashlib.sha256(host.read_bytes()).hexdigest(),
                   "scope": "accelerated 30min synthetic WAV, native Apple Speech + Go + SQLite",
                   "runs": results}, output, indent=2)
        output.write("\n")
    print(report)
    for r in results:print("save_audio",r["save_audio"],"seconds",r["duration_s"],"markers",r["literal_markers"],"rows",r["rows"])
if __name__=="__main__": main()
