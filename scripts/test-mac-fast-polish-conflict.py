"""Verify a real Apple Foundation Models result cannot overwrite a revised, synthetic file row."""
import argparse
from hashlib import sha256
import importlib.util
import json
import os
from pathlib import Path
import signal
import sqlite3
import subprocess
import tempfile

ROOT=Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location("life", ROOT/"scripts/test-mac-lifecycle.py")
life=importlib.util.module_from_spec(spec)
spec.loader.exec_module(life)


def run(app, work, previous):
    driver=life.build_quit_driver(work)
    wav=work/"fixture.wav"
    subprocess.run(["say","-v","Meijia (中文（台灣）)","-o",wav,"--data-format=LEI16@16000"],
                   input="首先確認合成測試的時間。接著整理這份語音記錄。最後核對每一個步驟。".encode(),check=True)
    profile=work/"profile";profile.mkdir()
    with sqlite3.connect(profile/"candidate.sqlite3") as c:
        c.execute("CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)")
        c.executemany("INSERT INTO settings(key,value) VALUES(?,?)",[(k,json.dumps(v)) for k,v in
            {"hotkey_enabled":{"typeless-recording":False,"copy-last":False},"ai_provider":"apple_on_device",
             "enable_ai_optimization":True,"apple_polishing_output_mode":"fast","save_audio":False}.items()])
    helper=str(app/"Contents/Resources/apple-foundation-models")
    live=life.Instance(app,profile,[wav]);child=None
    try:
        child=life.wait(lambda:next((pid for pid,ident in life.processes().items() if ident==(live.pid,helper)),None),
                        "owned fast-polish helper",30)
        assert live.active() and life.processes().get(child)==(live.pid,helper)
        os.kill(child,signal.SIGSTOP)
        assert life.query(profile,"SELECT count(*) FROM recording_commits")==[(1,)]
        with sqlite3.connect(profile/"candidate.sqlite3") as c:
            c.execute("UPDATE transcriptions SET processed_text='合成的並行修改',updated_at='2000-01-01 00:00:00' WHERE id=1")
        fields="SELECT id,raw_text,text,processed_text,CAST(updated_at AS TEXT),file_size,audio_path FROM transcriptions"
        reviewed=life.query(profile,fields)
        assert len(reviewed)==1 and reviewed[0][1]
        assert life.processes().get(child)==(live.pid,helper)
        os.kill(child,signal.SIGCONT)
        if previous:
            life.wait(lambda:life.ui_status(live.pid,"音檔已存入歷史"),"previous file job completed",65)
        else:
            life.wait(lambda:life.ui_status(live.pid,"未套用延後潤稿"),"visible stale fast result",65)
        current=life.query(profile,fields)
        assert len(current)==1 and current[0][1]==reviewed[0][1]
        preserved=current==reviewed
        if not previous:assert preserved
        assert life.query(profile,"SELECT count(*) FROM recording_commits")==[(1,)]
        live.terminate(driver)
    finally:
        if child and life.processes().get(child)==(live.pid,helper):os.kill(child,signal.SIGCONT)
        live.cleanup()
    # Exercise the same Quit boundary with the real packaged Apple helper.
    waiting=work/"waiting";waiting.mkdir()
    with sqlite3.connect(waiting/"candidate.sqlite3") as c:
        c.execute("CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)")
        c.executemany("INSERT INTO settings(key,value) VALUES(?,?)",[(k,json.dumps(v)) for k,v in
            {"hotkey_enabled":{"typeless-recording":False,"copy-last":False},"ai_provider":"apple_on_device",
             "enable_ai_optimization":True,"apple_polishing_output_mode":"wait_for_polished","save_audio":False}.items()])
    live=life.Instance(app,waiting,[wav]);child=None
    try:
        child=life.wait(lambda:next((p for p,ident in life.processes().items() if ident==(live.pid,helper)),None),
                        "owned waiting Apple helper",30)
        assert live.active() and life.processes().get(child)==(live.pid,helper)
        os.kill(child,signal.SIGSTOP)
        assert life.query(waiting,"SELECT count(*) FROM recording_commits")==[(0,)]
        live.terminate(driver)
    finally:
        if child and life.processes().get(child)==(live.pid,helper):os.kill(child,signal.SIGCONT)
        live.cleanup()
    life.wait(lambda:child not in life.processes(),"waiting Apple helper exited")
    immediate=life.query(waiting,"SELECT count(*) FROM transcriptions")[0][0]
    for _ in range(2):
        reopened=life.Instance(app,waiting,[])
        try:
            life.wait(lambda:life.query(waiting,"SELECT count(*) FROM recording_commits")==[(1,)],"single Apple recovery receipt")
            reopened.terminate(driver)
        finally:reopened.cleanup()
    rows=life.query(waiting,"SELECT raw_text,text,audio_path FROM transcriptions")
    assert len(rows)==1
    wavs=len(list((waiting/"audio").glob("*.wav")))
    if not previous:assert immediate==1 and rows[0][0] and rows[0][1] and rows[0][2] is None and wavs==0
    return dict(binary_sha256=sha256(live.exe.read_bytes()).hexdigest(),apple_model_used=True,
                baseline_present_before_model_exit=True,intervening_revision_preserved=preserved,
                raw_unchanged=True,history_rows=1,receipts=1,
                apple_wait_quit_rows_at_exit=immediate,apple_wait_quit_raw_preserved=bool(rows[0][0]),
                apple_wait_quit_retained_wavs=wavs,apple_wait_quit_receipts_after_two_restarts=1)


if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app",type=Path,required=True);parser.add_argument("--observe-previous",action="store_true")
    args=parser.parse_args()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="fast-conflict-",dir=ROOT/"out/v3-build") as tmp:
        print(json.dumps(run(args.app.resolve(),Path(tmp),args.observe_previous),indent=2))
