"""Measure one packaged GUI subtitle export from 1,800 s of generated speech and silence."""
import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import sqlite3
import statistics
import tempfile
import time

ROOT=Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location("preview_measure",ROOT/"scripts/measure-mac-preview.py")
preview=importlib.util.module_from_spec(spec)
spec.loader.exec_module(preview)
srt=preview.module("subtitle_acceptance","test-mac-subtitles.py")
life=preview.life

def run(app,work,modules):
    wav=preview.fixture(work)
    profile=work/"profile";profile.mkdir()
    with sqlite3.connect(profile/"candidate.sqlite3") as db:
        db.execute("CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME)")
        db.execute("INSERT INTO settings VALUES('hotkey_enabled',?,CURRENT_TIMESTAMP)",(json.dumps({"typeless-recording":False,"copy-last":False}),))
    driver=life.build_quit_driver(work)
    live=preview.session.launch(app,profile,[])
    pid=f"pid:{live.pid}";window=[];samples=[]
    def tree(label):
        return life.orca_ui("get-app-state","--app",pid,*window,"--query",label,"--no-screenshot")["snapshot"]["treeText"]
    def element(label,kind):
        match=re.search(r"(?m)^\s*(\d+) "+kind+r"(?: \(settable\))? "+re.escape(label)+r"(?:[,\s]|$)",tree(label))
        if not match:raise RuntimeError("missing subtitle control "+label)
        return match.group(1)
    def click(label):
        life.orca_ui("click","--app",pid,*window,"--element-index",element(label,"button"),"--no-screenshot")
    def field(label,path):
        life.orca_ui("set-value","--app",pid,*window,"--element-index",element(label,"(?:text field|text entry area)"),"--value",str(path),"--no-screenshot")
    out=work/"long.srt"
    try:
        click("字幕匯出")
        win=life.orca_ui("wait","--app",pid,"--window-title","SpeakSlow 3 · 字幕匯出","--timeout","10000")["windows"][0]
        window=["--window-id",str(win["id"])]
        field("來源媒體",wav);field("字幕目的地",out)
        started=time.monotonic()
        click("產生字幕")
        while time.monotonic()-started<600:
            samples.append(preview.usage.snapshot(live.pid))
            state=tree("字幕狀態")
            if "字幕已就緒" in state:break
            if "正在辨識字幕" not in state:raise RuntimeError("subtitle job failed")
            time.sleep(.5)
        else:raise RuntimeError("long subtitle job timed out")
        observed_ready=time.monotonic()-started
        click("儲存 SRT")
        life.wait(lambda:out.exists() and out.stat().st_size>0,"complete SRT on disk")
        observed_export=time.monotonic()-started
        assert life.query(profile,"SELECT (SELECT count(*) FROM transcriptions),(SELECT count(*) FROM recording_commits)")==[(0,0)]
        live.terminate(driver)
    finally:live.cleanup()
    env=os.environ.copy()
    if modules:env["NODE_PATH"]=str(modules)
    helper=app/"Contents/Resources/apple-speech"
    cues=json.loads(srt.checked(["node","-e",srt.LEGACY,helper,wav],env=env,cwd=ROOT))
    expected="\n\n".join(f"{n}\n{srt.stamp(c['start'])} --> {srt.stamp(c['end'])}\n{c['text']}" for n,c in enumerate(cues,1))+"\n"
    assert len(cues)>1 and cues[-1]["end"]>1770 and out.read_bytes()==expected.encode()
    complete=[sum(p["footprint_bytes"] for p in s["owned"]) for s in samples if s["owned"] and all(p["readable"] for p in s["owned"])]
    assert complete
    speech_pids={p["pid"] for s in samples for p in s["owned"] if p["process"]=="apple-speech"}
    decode_pids={p["pid"] for s in samples for p in s["owned"] if p["process"]=="media-pcm"}
    assert len(speech_pids)==len(decode_pids)==1
    return dict(binary_sha256=hashlib.sha256((app/"Contents/MacOS/SpeakSlow").read_bytes()).hexdigest(),
                speech_helper_sha256=hashlib.sha256(helper.read_bytes()).hexdigest(),
                source_seconds=1800,generated_utterances=120,cues=len(cues),
                first_ms=int(cues[0]["start"]*1000+.5),last_ms=int(cues[-1]["end"]*1000+.5),
                exact_v2_srt=True,output_bytes=out.stat().st_size,history_rows=0,receipts=0,
                click_to_observed_ready_seconds=observed_ready,click_to_observed_export_seconds=observed_export,
                observed_speech_processes=len(speech_pids),observed_decoders=len(decode_pids),
                samples=samples,complete_samples=len(complete),peak_owned_sample_bytes=max(complete),
                median_owned_sample_bytes=statistics.median(complete),scope="accelerated synthetic GUI file input; shared services recorded separately")

if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__);parser.add_argument("--app",type=Path,required=True)
    parser.add_argument("--legacy-node-modules",type=Path)
    args=parser.parse_args()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    directory=Path(tempfile.mkdtemp(prefix="subtitle-measure-",dir=ROOT/"out/v3-build"))
    with tempfile.TemporaryDirectory(dir=directory) as work:
        result=run(args.app.resolve(),Path(work),args.legacy_node_modules)
    output=directory/"resources.json"
    output.write_text(json.dumps(result,indent=2)+"\n");print(output)
