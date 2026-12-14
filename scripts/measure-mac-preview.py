"""Compare the visible Mac file pipeline on two packages and one 1,800 s synthetic WAV."""
import argparse
import hashlib
import importlib.util
import json
from pathlib import Path
import platform
import sqlite3
import statistics
import subprocess
import tempfile
import time
import wave

ROOT=Path(__file__).resolve().parents[1]
def module(name,file):
    spec=importlib.util.spec_from_file_location(name,ROOT/"scripts"/file)
    obj=importlib.util.module_from_spec(spec)
    spec.loader.exec_module(obj)
    return obj
session=module("session","test-mac-session-result.py")
usage=module("usage","measure-mac-go-idle.py")
life=session.life

def fixture(work):
    phrases=["今天整理會議紀錄，請保留測試資料。","下星期三再確認 Go 版本與 API 清單。"]
    clips=[]
    for i,phrase in enumerate(phrases):
        path=work/f"tts-{i}.wav"
        subprocess.run(["say","-v","Meijia (中文（台灣）)","-o",path,"--data-format=LEI16@16000"],input=phrase.encode(),check=True)
        with wave.open(str(path)) as wav:
            assert (wav.getnchannels(),wav.getsampwidth(),wav.getframerate())==(1,2,16000)
            clips.append(wav.readframes(wav.getnframes()))
    path=work/"generated.wav"
    with wave.open(str(path),"wb") as wav:
        wav.setparams((1,2,16000,0,"NONE","not compressed"))
        for i in range(120):
            clip=clips[i%len(clips)]
            assert 0<len(clip)<15*32000
            wav.writeframesraw(clip.ljust(15*32000,b"\0"))
    return path

def measure(app,profile,wav,driver):
    profile.mkdir()
    with sqlite3.connect(profile/"candidate.sqlite3") as db:
        db.execute("CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)")
        db.executemany("INSERT INTO settings(key,value) VALUES(?,?)",[(k,json.dumps(v)) for k,v in
                       {"save_audio":False,"paste_after_transcription":False,"enable_ai_optimization":False,
                        "hotkey_enabled":{"typeless-recording":False,"copy-last":False}}.items()])
    samples=[]
    preview_observations=0
    started=time.monotonic()
    live=life.Instance(app,profile,[wav])
    try:
        while time.monotonic()-started<600:
            assert live.active()
            samples.append(usage.snapshot(live.pid))
            if len(samples)%4==0 and life.ui_status(live.pid,"辨識預覽（可能修訂）"):
                preview_observations+=1
            # Wait for schema creation only at process startup.
            if life.query(profile,"SELECT count(*) FROM sqlite_master WHERE name='recording_commits'")==[(1,)]:
                rows=life.query(profile,"SELECT duration,file_size,raw_text,text,audio_path FROM transcriptions JOIN recording_commits ON transcription_id=id")
                if rows:break
            time.sleep(.5)
        else:raise RuntimeError("timed out waiting for 30-minute fixture commit")
        elapsed=time.monotonic()-started
        assert len(rows)==1 and rows[0][:2]==(1800,57600044) and rows[0][2] and rows[0][3] and rows[0][4] is None
        final=rows[0][3]
        life.wait(lambda:life.ui_status(live.pid,"音檔已存入歷史"),"completed file status")
        assert life.wait(lambda:final[:18] in session.state(live.pid,"本次辨識文字"),"completed result in panel")
        tail=[]
        for _ in range(4):
            time.sleep(.5)
            tail.append(usage.snapshot(live.pid))
        live.terminate(driver)
    finally:live.cleanup()
    totals=[]
    for sample in samples:
        if not sample["owned"] or not all(row["readable"] for row in sample["owned"]):
            continue  # A helper can exit between ps and proc_pid_rusage; retain the raw sample.
        totals.append(sum(row["footprint_bytes"] for row in sample["owned"]))
    if not totals:raise RuntimeError("no complete process-tree footprint measurements")
    return {"launch_to_observed_commit_s":elapsed,"owned_peak_sample_bytes":max(totals),"owned_median_sample_bytes":statistics.median(totals),
            "sample_count":len(samples),"incomplete_samples":len(samples)-len(totals),"preview_observations":preview_observations,"characters":len(final),"receipts":1,"samples":samples,"post_commit_samples":tail},(rows[0][2],final)

def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--before",type=Path,required=True)
    parser.add_argument("--after",type=Path,required=True)
    parser.add_argument("--pairs",type=int,default=2)
    args=parser.parse_args()
    if args.pairs<1:parser.error("--pairs must be positive")
    apps={"before":args.before.resolve(),"after":args.after.resolve()}
    assert apps["before"]!=apps["after"]
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    def digest(path):
        with path.open("rb") as f:return hashlib.file_digest(f,"sha256").hexdigest()
    helpers={digest(a/"Contents/Resources/apple-speech") for a in apps.values()}
    if len(helpers)!=1:raise RuntimeError("pair requires identical Apple Speech helper")
    root=ROOT/"out/v3-build"; result_dir=Path(tempfile.mkdtemp(prefix="preview-measure-",dir=root))
    with tempfile.TemporaryDirectory(dir=result_dir) as tmp:
        work=Path(tmp);wav=fixture(work);driver=life.build_quit_driver(work)
        report={"scope":"new GUI process, Launch Services file input, shared system model cache, 0.5s sampling; separate shared services",
                "wav_sha256":digest(wav),"duration_s":1800,"utterances":120,"macos":platform.mac_ver()[0],"arch":platform.machine(),
                "helper_sha256":helpers.pop(),"binaries":{k:digest(v/"Contents/MacOS/SpeakSlow") for k,v in apps.items()},"runs":[]}
        first=None
        order=[]
        for pair in range(args.pairs):
            order.extend(("before","after") if pair%2==0 else ("after","before"))
        for i,key in enumerate(order):
            trial,text=measure(apps[key],work/f"profile-{i}",wav,driver)
            if first is None:first=text
            trial.update(host=key,raw_matches_first=text[0]==first[0],final_matches_first=text[1]==first[1])
            report["runs"].append(trial)
        output=result_dir/"resources.json";output.write_text(json.dumps(report,indent=2)+"\n")
        print(output)
if __name__=="__main__":main()
