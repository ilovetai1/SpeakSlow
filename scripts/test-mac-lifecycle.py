"""Run quit, abrupt exit and recovery against disposable Launch Services instances.

Only generated speech and newly created profiles are used. The caller may pass
--cancel-ui to exercise the real control-panel cancel button using Orca.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import signal
import sqlite3
import subprocess
import tempfile
import time
import wave

ROOT = Path(__file__).resolve().parents[1]

def wait(check, description, seconds=15):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        result = check()
        if result:
            return result
        time.sleep(.05)
    raise RuntimeError("Timed out: " + description)

def query(profile, sql, args=()):
    db = profile / "candidate.sqlite3"
    if not db.exists():
        return []
    with sqlite3.connect(db.as_uri()+"?mode=ro", uri=True) as conn:
        return conn.execute(sql, args).fetchall()

def processes():
    out = subprocess.check_output(["ps","-axo","pid=,ppid=,comm="],text=True)
    return {int(p):(int(parent),args) for p,parent,args in
            (line.strip().split(None,2) for line in out.splitlines() if line.strip())}

def fixtures(work):
    short = work/"short.wav"
    subprocess.run(["say","-v","Eddy (中文（台灣）)","-o",short,
                    "--data-format=LEI16@16000","這是一段錄音救援測試。"],check=True)
    with wave.open(str(short)) as wav:
        assert wav.getframerate()==16000 and wav.getsampwidth()==2 and wav.getnchannels()==1
        frames = wav.readframes(wav.getnframes())
    assert len(frames)>48000
    long = work/"long.wav"
    with wave.open(str(long),"wb") as wav:
        wav.setparams((1,2,16000,0,"NONE","not compressed"))
        wav.writeframesraw(frames)
        remaining = 1800*32000-len(frames)
        silence = bytes(65536)
        while remaining:
            n = min(remaining,len(silence))
            wav.writeframesraw(silence[:n])
            remaining -= n
    return long,short

def build_quit_driver(work):
    # NSRunningApplication targets one PID even if another candidate has the
    # same bundle ID. It posts the normal Quit request without killing the app.
    source = work/"quit.swift"
    source.write_text('''import AppKit
let args = CommandLine.arguments
guard args.count == 3, let pid = Int32(args[1]),
      let app = NSRunningApplication(processIdentifier: pid),
      app.bundleIdentifier == "com.speakslow.v3.candidate",
      app.executableURL?.resolvingSymlinksInPath().path == args[2],
      app.terminate() else { exit(1) }
''')
    driver = work/"quit"
    subprocess.run(["xcrun","swiftc","-module-cache-path",ROOT/"out/v3-build/swift-cache",source,"-o",driver],check=True)
    return driver

class Instance:
    def __init__(self, app, profile, files):
        subprocess.run(["open","-g","-n","-a",app,*files,"--args","-profile",profile],check=True)
        self.locate(app,profile)

    @classmethod
    def started_by_app(cls,app,profile):
        instance = cls.__new__(cls)
        instance.locate(app,profile)
        return instance

    def locate(self,app,profile):
        self.exe = app/"Contents/MacOS/SpeakSlow"
        self.profile = profile
        self.command = f"{self.exe} -profile {profile}"
        self.pid = wait(lambda: next((p for p,(_,exe) in processes().items() if exe==str(self.exe) and self.matches_profile(p)),None),
                        "new candidate with exact disposable profile")

    def matches_profile(self, pid):
        command=subprocess.run(["ps","-ww","-p",str(pid),"-o","command="],capture_output=True,text=True)
        return command.returncode==0 and command.stdout.strip()==self.command

    def active(self):
        return self.matches_profile(self.pid)

    def terminate(self, quit_driver, abrupt=False):
        if not self.active():
            raise RuntimeError("test instance already exited")
        if abrupt:
            os.kill(self.pid,signal.SIGKILL)
        else:
            subprocess.run([quit_driver,str(self.pid),self.exe],check=True)
        wait(lambda: not self.active(),"test app exit")

    def cleanup(self):
        if self.active():
            os.kill(self.pid,signal.SIGTERM)
            wait(lambda: not self.active(),"test-only cleanup")

def capture_state(app,profile,short,live):
    def checkpoint():
        paths=list((profile/"audio").glob("*.wav"))
        child=next((p for p,(parent,cmd) in processes().items() if parent==live.pid
                    and Path(cmd)==app/"Contents/Resources/apple-speech"),None)
        if child and len(paths)==1 and paths[0].stat().st_size>max(320044,short.stat().st_size):
            return paths[0],child
    return wait(checkpoint,"at least ten seconds on disk and live owned recognizer")

def orca_ui(*args):
    orca=os.environ.get("ORCA_CLI_COMMAND","orca")
    out=subprocess.check_output([orca,"computer",*args,"--json"],text=True)
    reply=json.loads(out)
    if not reply.get("ok"):raise RuntimeError("Orca action failed")
    return reply["result"]

def ui_status(pid, text):
    result=orca_ui("get-app-state","--app","pid:"+str(pid),"--query",text,"--no-screenshot")
    return re.search(r"(?m)^\s*\d+ text [^\n]*"+re.escape(text),result["snapshot"]["treeText"]) is not None

def assert_queue_results(pid, expected):
    target = f"pid:{pid}"
    def window(title):
        win = orca_ui("wait", "--app", target, "--window-title", title, "--timeout", "10000")["windows"][0]
        return ["--window-id", str(win["id"])]
    main = window("SpeakSlow 3 · 語音輸入")
    tree = orca_ui("get-app-state", "--app", target, *main, "--query", "音檔處理結果",
                   "--no-screenshot")["snapshot"]["treeText"]
    button = re.search(r"(?m)^\s*(\d+) button 音檔處理結果(?:[,\s]|$)", tree)
    assert button
    orca_ui("click", "--app", target, *main, "--element-index", button.group(1), "--no-screenshot")
    report = window("SpeakSlow 3 · 音檔處理結果")
    state = orca_ui("get-app-state", "--app", target, *report, "--no-screenshot")["snapshot"]["treeText"]
    rows = [row for row in state.splitlines() if re.search(r"\d+ table row ", row)]
    assert len(rows) == len(expected)
    for row, (name, status) in zip(rows, expected):
        assert name in row and status in row, "unexpected synthetic file result or order"


def interrupted(app,profile,long,short,driver,mode,check_ui):
    abrupt=mode=="abrupt_exit"
    helper_fault=mode in ("helper_failure","helper_timeout")
    live=Instance(app,profile,[long] if helper_fault else [long,short])
    diagnostics={}
    try:
        spool,child=capture_state(app,profile,short,live)
        if helper_fault:
            helper=str(app/"Contents/Resources/apple-speech")
            assert processes().get(child)==(live.pid,helper)
            started=time.monotonic()
            paused=mode=="helper_timeout"
            os.kill(child,signal.SIGSTOP if paused else signal.SIGKILL)
            def closed_wav():
                with wave.open(str(spool)) as wav:
                    return wav.getnframes()*2==spool.stat().st_size-44
            try:
                wait(closed_wav,"failed recognizer releases a sealed recovery WAV",45)
            finally:
                if paused and processes().get(child)==(live.pid,helper):
                    os.kill(child,signal.SIGCONT)
            diagnostics["fault_to_sealed_seconds"]=round(time.monotonic()-started,3)
            assert live.active()
            if check_ui:
                expected="Apple 語音服務逾時" if paused else "Apple 語音服務已中斷"
                wait(lambda:ui_status(live.pid,expected),"distinct worker status in the control panel")
                diagnostics["control_panel_error"]=expected
        live.terminate(driver,abrupt)
    finally:
        live.cleanup()
    wait(lambda: child not in processes(),"owned recognizer exit")
    assert query(profile,"SELECT count(*) FROM transcriptions")==[(0,)]
    assert query(profile,"SELECT count(*) FROM recording_discards")==[(0,)]
    persisted=(spool.stat().st_size-44)//2*2
    assert 320000 <= persisted < 1800*32000
    assert list((profile/"audio").glob("*.wav"))==[spool]
    with wave.open(str(spool)) as wav: before_recovery=wav.getnframes()*2
    assert before_recovery==(0 if abrupt else persisted), "quit must seal before exit; crash recovery repairs on reopen"
    for _ in range(2):
        recovered=Instance(app,profile,[])
        try:
            rows=wait(lambda:query(profile,"SELECT t.id,t.file_size,length(t.raw_text),c.job_id FROM transcriptions t JOIN recording_commits c ON t.id=c.transcription_id"),"recovery receipt")
            assert rows==[(1,persisted+44,0,spool.stem)]
            with wave.open(str(spool)) as wav: assert wav.getnframes()*2==persisted
            recovered.terminate(driver)
        finally:
            recovered.cleanup()
    subprocess.run([live.exe,"-profile",profile,"-retry-id","1"],check=True,capture_output=True)
    assert query(profile,"SELECT count(*),sum(length(t.raw_text)>0) FROM transcriptions t JOIN recording_commits c ON t.id=c.transcription_id")==[(1,1)]
    return {"persisted_pcm_bytes":persisted,"header_bytes_before_recovery":before_recovery,"queued_files_submitted":0 if helper_fault else 1,"queued_files_started":0,"helper_exited":True,
            "rows_after_two_reopens":1,"same_row_retranscribed":True,**diagnostics}

def cancel_ui(app,profile,long,short,driver):
    live=Instance(app,profile,[long,short])
    try:
        spool,child=capture_state(app,profile,short,live)
        target="pid:"+str(live.pid)
        def button():
            state=orca_ui("get-app-state","--app",target,"--query","取消目前工作","--no-screenshot")
            return re.search(r"(?m)^\s*(\d+) button 取消目前工作(?:\s|$)",state["snapshot"]["treeText"])
        index=wait(button,"control-panel cancel button").group(1)
        orca_ui("click","--app",target,"--element-index",index,"--no-screenshot")
        wait(lambda: not spool.exists() and child not in processes(),"discard and helper release")
        rows=wait(lambda:query(profile,"SELECT c.job_id,t.file_size,length(t.raw_text)>0 FROM transcriptions t JOIN recording_commits c ON t.id=c.transcription_id"),"queued short file commit")
        with wave.open(str(short)) as wav: size=wav.getnframes()*2+44
        assert len(rows)==1 and rows[0][0]!=spool.stem and rows[0][1:]==(size,1)
        assert query(profile,"SELECT count(*) FROM recording_discards WHERE job_id=?",(spool.stem,))==[(1,)]
        wait(lambda:ui_status(live.pid,"音檔已存入歷史"),
             "control panel confirms queued file")
        assert_queue_results(live.pid, [(long.name, "已取消"), (short.name, "音檔已存入歷史")])
        live.terminate(driver)
    finally:
        live.cleanup()
    reopened=Instance(app,profile,[])
    try:
        assert query(profile,"SELECT count(*) FROM transcriptions")==[(1,)]
        reopened.terminate(driver)
    finally:
        reopened.cleanup()
    return {"discarded_spool_removed":True,"discard_recorded":True,"helper_exited":True,
            "queued_file_committed_once":True,"control_panel_status_confirmed":True,"per_file_cancel_and_commit_visible":True,"rows_after_reopen":1}

def main():
    args=argparse.ArgumentParser(description=__doc__)
    args.add_argument("--app",type=Path,default=ROOT/"out/v3-build/current.app")
    args.add_argument("--cancel-ui",action="store_true")
    args=args.parse_args()
    app=args.app.resolve()
    work=Path(tempfile.mkdtemp(prefix="lifecycle-",dir=ROOT/"out/v3-build"))
    long,short=fixtures(work)
    driver=build_quit_driver(work)
    report={"host_sha256":hashlib.sha256((app/"Contents/MacOS/SpeakSlow").read_bytes()).hexdigest()}
    if args.cancel_ui:
        assert any(x["id"]=="accessibility" and x["status"]=="granted" for x in orca_ui("permissions")["permissions"])
    for name in ["normal_quit","abrupt_exit","helper_failure","helper_timeout"]:
        report[name]=interrupted(app,work/name,long,short,driver,name,args.cancel_ui)
    if args.cancel_ui:
        report["cancel_button"]=cancel_ui(app,work/"cancel",long,short,driver)
    path=work/"results.json"
    path.write_text(json.dumps(report,indent=2)+"\n")
    print(path)

if __name__=="__main__":main()
