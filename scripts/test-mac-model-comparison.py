"""Compare the packaged Mac history UI with v2's real Apple replay on synthetic recordings."""
import argparse
from hashlib import sha256
import importlib.util
import json
import os
from pathlib import Path
import re
import signal
import sqlite3
import subprocess
import tempfile
import time
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ROOT=Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location("retention",ROOT/"scripts/test-mac-audio-retention.py")
retention=importlib.util.module_from_spec(spec)
spec.loader.exec_module(retention)
life=retention.life
REFERENCE="今天要做語音測試，這是一個測試。"
LEGACY="""
const {AppleSpeechManager}=require('./src/helpers/appleSpeechManager');
const {SpeechEngineManager}=require('./src/helpers/speechEngineManager');
(async()=>{
 const [helper,file,speechProfile,first]=process.argv.slice(1);
 const apple=new AppleSpeechManager({helperPath:helper});
 const database={getSetting:(k,d)=>k==='asr_engine'?'apple':d};
 const m=new SpeechEngineManager({database,apple,sherpa:{}});
 try{
  await m.initialize();
  const r=await m.compareAppleFilePath(file,1,{speechProfile,first});
  if(!r.success)throw Error('incomplete');
  const {characterErrorRate}=await import('./src/utils/transcriptComparison.mjs');
  let reference='';for await(const c of process.stdin)reference+=c;
  for(const row of r.results)row.score=characterErrorRate(reference,row.text);
  process.stdout.write(JSON.stringify(r));
 }finally{await apple.dispose()}
})().catch(()=>process.exit(1))
"""

def state(profile):
    with sqlite3.connect((profile/"candidate.sqlite3").as_uri()+"?mode=ro",uri=True) as c:
        return [c.execute("SELECT * FROM "+t+" ORDER BY rowid").fetchall() for t in
                ("transcriptions","recording_commits","recording_discards","dictionary","settings")]

def run(app,work,endpoint):
    profile=work/"profile";audio=profile/"imported-audio";audio.mkdir(parents=True)
    wav=audio/"fixture.wav"
    voice=work/"voice.wav"
    subprocess.run(["say","-v","Meijia (中文（台灣）)","-o",voice,"--data-format=LEI16@16000"],
                   input=REFERENCE.encode(),check=True)
    subprocess.run(["afconvert","-f","WAVE","-d","LEI16@44100","-c","2",voice,wav],check=True)
    aiff=audio/"other.aiff"
    subprocess.run(["afconvert","-f","AIFF","-d","BEI16@44100","-c","2",voice,aiff],check=True)
    second_hash=sha256(aiff.read_bytes()).hexdigest()
    source_hash=sha256(wav.read_bytes()).hexdigest()
    driver=life.build_quit_driver(work)
    with sqlite3.connect(profile/"candidate.sqlite3") as c:
        c.execute("CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)")
        settings={"hotkey_enabled":{"typeless-recording":False,"copy-last":False},
                  "apple_response_profile":"dictation","enable_ai_optimization":True,"ai_provider":"custom","ai_model":"fixture",
                  "ai_api_key":"fixture","ai_base_url":endpoint}
        c.executemany("INSERT INTO settings(key,value) VALUES(?,?)",[(k,json.dumps(v)) for k,v in settings.items()])
    seed=retention.session.launch(app,profile,[])
    try:seed.terminate(driver)
    finally:seed.cleanup()
    with sqlite3.connect(profile/"candidate.sqlite3") as c:
        c.execute("INSERT INTO transcriptions(id,raw_text,text,processed_text,audio_path) VALUES(1,'舊原文','合成比較紀錄','舊定稿',?)",(str(wav),))
        c.execute("INSERT INTO recording_commits VALUES('fixture',1)")
        c.execute("INSERT INTO transcriptions(id,raw_text,text,audio_path,created_at) VALUES(2,'合成原文','第二份合成比較',?,'2000-01-01')",(str(aiff),))
        c.execute("INSERT INTO recording_commits VALUES('fixture-second',2)")
        c.execute("INSERT INTO dictionary(original,replacement) VALUES('測試','故意不同的合成詞')")
    original=state(profile)
    db=profile/"candidate.sqlite3"
    db_hash=sha256(db.read_bytes()).hexdigest()
    helper=app/"Contents/Resources/apple-speech"
    report=dict(host_sha256=sha256((app/"Contents/MacOS/SpeakSlow").read_bytes()).hexdigest(),
                helper_sha256=sha256(helper.read_bytes()).hexdigest(),source_sha256=source_hash,pairs=[])
    live=retention.session.launch(app,profile,[])
    ui=retention.Controls(live)
    def window(title):
        w=life.orca_ui("wait","--app",ui.app,"--window-title",title,"--timeout","10000")["windows"][0]
        ui.window=["--window-id",str(w["id"])]
    def open_compare():
        window("SpeakSlow 3 · 歷史");ui.click("辨識模式比較");window("SpeakSlow 3 · 辨識模式比較")
    def close_compare():
        m=re.search(r"(?m)^\s*(\d+) close button",ui.tree("close button"));assert m
        life.orca_ui("click","--app",ui.app,*ui.window,"--element-index",m.group(1),"--no-screenshot")
    def child():
        return next((p for p,ident in life.processes().items() if ident==(live.pid,str(helper))),None)
    def seen(label,text):
        life.wait(lambda:text in ui.tree(label),label,45)
    try:
        ui.open("查看歷史","SpeakSlow 3 · 歷史");open_compare()
        for speech,first in [("accurate","speech"),("responsive","dictation")]:
            def legacy():
                run=subprocess.run(["node","-e",LEGACY,str(helper),str(wav),speech,first],cwd=ROOT,
                                   input=REFERENCE.encode(),capture_output=True,check=True)
                result=json.loads(run.stdout);assert result["audioSha256"]==source_hash
                return result
            old=legacy() if first=="speech" else None
            if first=="dictation":
                ui.click("即時回饋","radio button")
                ui.click("先執行 Dictation","checkbox")
            ui.field("比較參考文字",REFERENCE)
            start=time.monotonic();ui.click("開始比較");seen("模式比較狀態","已完成兩輪比較")
            elapsed=time.monotonic()-start
            if old is None:old=legacy()
            measured=[]
            for i,r in enumerate(old["results"]):
                pos=("第一輪","第二輪")[i]
                assert r["success"] and r["text"].strip()
                seen(pos+"原文",r["text"])
                errors=r["score"]["errors"];chars=r["score"]["characters"]
                seen(pos+"字元錯誤率",f"（{errors}／{chars}）")
                timing=re.search(r"準備 ([\d.]+) ms\s+首次文字 ([\d.]+) ms\s+音訊結束到定稿 ([\d.]+) ms",ui.tree(pos+"時間"))
                assert timing, "missing comparison timing"
                native=dict(zip(("prepareMs","firstTextMs","audioEndToFinalMs"),map(float,timing.groups())))
                measured.append(dict(profile=r["profile"],raw_equal=True,cer_errors=errors,reference_characters=chars,
                                     go_timings=native,legacy_timings=r["timings"]))
            assert elapsed>=2*old["results"][0]["duration"]-.1
            report["pairs"].append(dict(order=first,speech=speech,first_host="v2" if first=="speech" else "go",observed_seconds=round(elapsed,3),results=measured))
            assert state(profile)==original
        ui.click("開始比較")
        pid=life.wait(child,"first comparison helper");assert life.processes().get(pid)==(live.pid,str(helper))
        os.kill(pid,signal.SIGKILL)
        seen("模式比較狀態","有未完成項目")
        seen("第二輪原文",old["results"][1]["text"])
        assert state(profile)==original
        ui.click("開始比較");pid=life.wait(child,"timeout-owned helper")
        assert life.processes().get(pid)==(live.pid,str(helper))
        started=time.monotonic();os.kill(pid,signal.SIGSTOP)
        try:
            seen("模式比較狀態","有未完成項目")
            seen("第一輪時間","逾時")
            seen("第二輪原文",old["results"][1]["text"])
        finally:
            if life.processes().get(pid)==(live.pid,str(helper)):os.kill(pid,signal.SIGCONT)
        report["timeout_then_second_result_seconds"]=round(time.monotonic()-started,3)
        assert state(profile)==original
        ui.click("開始比較");life.wait(child,"cancellable helper");ui.click("取消比較")
        seen("模式比較狀態","比較已取消");assert not child() and state(profile)==original
        ui.click("開始比較");life.wait(child,"window-owned helper");close_compare()
        life.wait(lambda:not child(),"comparison window closed helper")
        open_compare();ui.click("開始比較");pid=life.wait(child,"selection-owned helper")
        def select_record(label):
            window("SpeakSlow 3 · 歷史")
            row=life.wait(lambda:re.search(r"(?m)^\s*(\d+) table row [^\n]*"+label,ui.tree(label)),"saved fixture row")
            life.orca_ui("click","--app",ui.app,*ui.window,"--element-index",row.group(1),"--no-screenshot")
        select_record("第二份合成比較")
        life.wait(lambda:pid not in life.processes(),"row switch released old helper")
        open_compare();ui.click("開始比較");seen("模式比較狀態","已完成兩輪比較")
        seen("第一輪字元錯誤率","未填參考文字")
        ui.field("比較參考文字",REFERENCE)
        seen("第一輪字元錯誤率","／14）")
        assert state(profile)==original and sha256(aiff.read_bytes()).hexdigest()==second_hash
        close_compare();select_record("合成比較紀錄")
        open_compare();ui.click("開始比較");life.wait(child,"source-change helper")
        st=wav.stat();os.utime(wav,ns=(st.st_atime_ns,st.st_mtime_ns+2_000_000_000))
        seen("模式比較狀態","已變更");assert not child() and state(profile)==original
        ui.click("開始比較");pid=life.wait(child,"quit-owned helper")
        live.terminate(driver);life.wait(lambda:pid not in life.processes(),"quit released helper")
    finally:live.cleanup()
    assert state(profile)==original and sha256(wav.read_bytes()).hexdigest()==source_hash
    assert sha256(db.read_bytes()).hexdigest()==db_hash
    assert not list((profile/"audio").glob("*.wav")) and set(audio.iterdir())=={wav,aiff}
    return dict(**report,single_mode_failure_continued=True,cancel_and_close_released_helper=True,
                changed_source_refused=True,normal_quit_released_helper=True,settings_history_dictionary_and_receipts_unchanged=True,
                selection_switch_cancelled=True,imported_stereo_aiff_replayed=True,reference_edited_after_result=True,sqlite_file_unchanged=True,no_new_recordings=True,physical_microphone=False,target_delivery_measured=False)

def long_cancel(app,work):
    spec=importlib.util.spec_from_file_location("usage",ROOT/"scripts/measure-mac-go-idle.py")
    usage=importlib.util.module_from_spec(spec);spec.loader.exec_module(usage)
    long,_=life.fixtures(work)
    profile=work/"profile";audio=profile/"imported-audio";audio.mkdir(parents=True)
    saved=audio/"long.wav";long.rename(saved)
    db=profile/"candidate.sqlite3"
    with sqlite3.connect(db) as c:
        c.execute("CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)")
        c.execute("INSERT INTO settings(key,value) VALUES('hotkey_enabled',?)",
                  (json.dumps({"typeless-recording":False,"copy-last":False}),))
    driver=life.build_quit_driver(work)
    seed=retention.session.launch(app,profile,[])
    try:seed.terminate(driver)
    finally:seed.cleanup()
    with sqlite3.connect(db) as c:
        c.execute("INSERT INTO transcriptions(id,text,raw_text,audio_path) VALUES(1,'長音檔測試','合成原文',?)",(str(saved),))
        c.execute("INSERT INTO recording_commits VALUES('long',1)")
    db_hash=sha256(db.read_bytes()).hexdigest()
    def has_fd(pid):
        return subprocess.run(["/usr/sbin/lsof","-n","-P","-a","-p",str(pid),"-Ff",saved],
                              stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,timeout=8).returncode==0
    live=retention.session.launch(app,profile,[])
    try:
        ui=retention.Controls(live);ui.open("查看歷史","SpeakSlow 3 · 歷史")
        ui.click("辨識模式比較")
        win=life.orca_ui("wait","--app",ui.app,"--window-title","SpeakSlow 3 · 辨識模式比較","--timeout","10000")
        ui.window=["--window-id",str(win["windows"][0]["id"])]
        before=usage.snapshot(live.pid)
        assert not has_fd(live.pid)
        ui.click("開始比較")
        speech=str(app/"Contents/Resources/apple-speech")
        def helper():return next((p for p,ident in life.processes().items() if ident==(live.pid,speech)),None)
        child=life.wait(helper,"long audio owned recognizer")
        assert has_fd(live.pid)
        samples=[]
        for _ in range(12):
            assert helper()==child
            samples.append(usage.snapshot(live.pid));time.sleep(.20)
        start=time.monotonic_ns()
        ui.click("取消比較");ui.shows("模式比較狀態","比較已取消")
        life.wait(lambda:not helper() and not has_fd(live.pid),"source descriptor and recognizer release")
        cancel_ms=(time.monotonic_ns()-start)/1_000_000
        live.terminate(driver)
    finally:live.cleanup()
    assert sha256(db.read_bytes()).hexdigest()==db_hash and saved.stat().st_size==57_600_044
    return dict(host_sha256=sha256(live.exe.read_bytes()).hexdigest(),scope="first seconds of real-time comparison, synthetic 1800-second WAV",
                wav_bytes=saved.stat().st_size,before=before,samples=samples,observed_cancel_and_release_ms=cancel_ms,
                sqlite_file_unchanged=True,source_fd_released=True,helper_exited=True,full_replay=False)


if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__);parser.add_argument("--app",type=Path,required=True)
    parser.add_argument("--long-cancel",action="store_true",help="sample a real-time comparison while a 30-minute synthetic source is open")
    args=parser.parse_args()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    if args.long_cancel:
        with tempfile.TemporaryDirectory(prefix="long-compare-",dir=ROOT/"out/v3-build") as tmp:
            print(json.dumps(long_cancel(args.app.resolve(),Path(tmp)),indent=2))
        raise SystemExit(0)
    requests=[]
    class Trap(BaseHTTPRequestHandler):
        def log_message(self,*args):pass
        def do_POST(self):
            requests.append(1); self.send_error(503)
    with ThreadingHTTPServer(("127.0.0.1",0),Trap) as server:
        threading.Thread(target=server.serve_forever,daemon=True).start()
        try:
            with tempfile.TemporaryDirectory(prefix="model-compare-",dir=ROOT/"out/v3-build") as tmp:
                report=run(args.app.resolve(),Path(tmp),f"http://127.0.0.1:{server.server_port}/v1")
            assert not requests
            print(json.dumps(dict(**report,polishing_requests=len(requests)),indent=2))
        finally:server.shutdown()
