"""Read provisional text in a packaged candidate with generated audio only."""
import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import subprocess
import wave
import signal
import tempfile
import time

ROOT=Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location("session",ROOT/"scripts/test-mac-session-result.py")
session=importlib.util.module_from_spec(spec)
spec.loader.exec_module(session)
life=session.life

def row_count(profile):
    return life.query(profile,"SELECT (SELECT count(*) FROM transcriptions),(SELECT count(*) FROM recording_commits)")[0]

def panel_text(pid):
    content=session.state(pid,"本次辨識文字")
    match=re.search(r"(?m)^\s*\d+ text entry area (.*本次辨識文字.*)$",content)
    if not match:
        raise RuntimeError("missing candidate result field")
    return match.group(1).replace("本次辨識文字","",1).strip().removeprefix(", Value:").strip()

def provisional(pid):
    return panel_text(pid) if life.ui_status(pid,"辨識預覽（可能修訂）") else ""

def run(app,work):
    long,short=life.fixtures(work)
    later=work/"later.wav"
    subprocess.run(["say","-v","Meijia (中文（台灣）)","-o",later,"--data-format=LEI16@16000","下午出發以前，請再檢查一次行李。"],check=True)
    with wave.open(str(later)) as wav:
        assert (wav.getnchannels(),wav.getsampwidth(),wav.getframerate()) == (1,2,16000)
        later_frames=wav.readframes(wav.getnframes())
    with long.open("r+b") as stream:
        assert stream.read(44)[36:40]==b"data"
        stream.seek(44+900*32000)
        stream.write(later_frames)
    driver=life.build_quit_driver(work)
    stats={}
    for outcome in ("complete","cancel","helper_failure"):
        profile=work/outcome
        start=time.monotonic()
        live=session.launch(app,profile,[long])
        try:
            first=life.wait(lambda:provisional(live.pid),"revisable text in control panel",30)
            observed_ms=round((time.monotonic()-start)*1000)
            assert "disabled" in session.state(live.pid,"複製結果").lower()
            assert row_count(profile)==(0,0)
            if outcome=="complete":
                life.wait(lambda:bool((text:=provisional(live.pid)) and text!=first),"later preview differs",60)
                assert row_count(profile)==(0,0)
                life.wait(lambda:life.ui_status(live.pid,"音檔已存入歷史"),"file committed",90)
                saved=life.query(profile,"SELECT text FROM transcriptions JOIN recording_commits ON transcription_id=id")
                assert len(saved)==1 and saved[0][0] and saved[0][0] in session.state(live.pid,"本次辨識文字")
                assert not provisional(live.pid) and "disabled" not in session.state(live.pid,"複製結果").lower()
            else:
                if outcome=="cancel":
                    tree=session.state(live.pid,"取消目前工作")
                    button=re.search(r"(?m)^\s*(\d+) button 取消目前工作",tree)
                    assert button
                    life.orca_ui("click","--app",f"pid:{live.pid}","--element-index",button.group(1),"--no-screenshot")
                    life.wait(lambda:life.ui_status(live.pid,"已取消"),"cancelled")
                else:
                    helper=next(pid for pid,(parent,exe) in life.processes().items()
                                if parent==live.pid and Path(exe)==app/"Contents/Resources/apple-speech")
                    os.kill(helper,signal.SIGKILL)
                    life.wait(lambda:life.ui_status(live.pid,"音檔辨識失敗"),"owned helper failure")
                assert not provisional(live.pid) and row_count(profile)==(0,0)
                assert "disabled" in session.state(live.pid,"複製結果").lower()
                assert panel_text(live.pid)==""
            stats[outcome]={"observed_preview_chars":len(first),"launch_to_ax_observation_ms":observed_ms,
                            "rows_and_receipts_after":row_count(profile)}
            live.terminate(driver)
        finally:
            live.cleanup()
    return {"binary_sha256":hashlib.sha256((app/"Contents/MacOS/SpeakSlow").read_bytes()).hexdigest(),
            "scope":"accelerated synthetic file, Launch Services and local control-panel readback",
            "scenarios":stats,"physical_microphone":False,"target_field_timed":False}

if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app",type=Path,required=True)
    args=parser.parse_args()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="preview-",dir=ROOT/"out/v3-build") as temp:
        print(json.dumps(run(args.app.resolve(),Path(temp)),indent=2))
