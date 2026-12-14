"""Exercise the Mac history window against a generated v2 snapshot and copied media."""
import argparse
import hashlib
import importlib.util
import json
from pathlib import Path
import re
import sqlite3
import subprocess
import tempfile
import time
import wave

ROOT=Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location("lifecycle",ROOT/"scripts/test-mac-lifecycle.py")
life=importlib.util.module_from_spec(spec);spec.loader.exec_module(life)

usage_spec=importlib.util.spec_from_file_location("usage",ROOT/"scripts/measure-mac-go-idle.py")
usage=importlib.util.module_from_spec(usage_spec);usage_spec.loader.exec_module(usage)

def seed(work):
    audio=work/"copies";audio.mkdir()
    voice=work/"tts.wav"
    subprocess.run(["say","-v","Meijia (中文（台灣）)","-r","155","-o",voice,
                    "--data-format=LEI16@16000","請加上一個微笑表情符號。"],check=True)
    subprocess.run(["afconvert","-f","AIFF","-d","BEI16@44100","-c","2",voice,audio/"legacy.aiff"],check=True)
    # Only this silent clip is played through the system output.
    with wave.open(str(audio/"silent.wav"),"wb") as f:
        f.setparams((1,2,16000,0,"NONE","not compressed"));f.writeframes(bytes(5*32000))
    with wave.open(str(audio/"long.wav"),"wb") as f:
        f.setparams((1,2,16000,0,"NONE","not compressed"))
        block=bytes(64000)
        for _ in range(900): f.writeframesraw(block)
    snap=work/"v2.snapshot"
    with sqlite3.connect(snap) as db:
        db.executescript("""
        CREATE TABLE transcriptions(id INTEGER PRIMARY KEY AUTOINCREMENT,text TEXT NOT NULL,raw_text TEXT,
          processed_text TEXT,confidence REAL,language TEXT,duration REAL,file_size INTEGER,audio_path TEXT,
          created_at DATETIME DEFAULT CURRENT_TIMESTAMP,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);
        CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);
        CREATE TABLE dictionary(id INTEGER PRIMARY KEY AUTOINCREMENT,original TEXT,replacement TEXT,
          category TEXT DEFAULT '',enabled INTEGER DEFAULT 1,created_at DATETIME DEFAULT CURRENT_TIMESTAMP);
        CREATE TABLE recording_commits(job_id TEXT PRIMARY KEY,transcription_id INTEGER NOT NULL);
        INSERT INTO recording_commits VALUES('existing-v2',120);
        """)
        for i in range(1,121):
            final,raw,processed,path=f"定稿 {i:03}",f"辨識 {i:03}",None,None
            if i==1:final,raw,processed="","Older_Needle%_留存","早期驗收定稿"
            if i==118:final,path="長錄音驗收","/v2/audio/long.wav"
            if i==119:final,path="播放驗收","/v2/audio/silent.wav"
            if i==120:final,raw,path="重辨前定稿","重辨前原文","/v2/audio/legacy.aiff"
            db.execute("INSERT INTO transcriptions(id,text,raw_text,processed_text,audio_path) VALUES(?,?,?,?,?)",
                       (i,final,raw,processed,path))
    return snap,audio

def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app",type=Path,default=ROOT/"out/v3-build/current.app")
    app=parser.parse_args().app.resolve();exe=app/"Contents/MacOS/SpeakSlow"
    work=Path(tempfile.mkdtemp(prefix="history-",dir=ROOT/"out/v3-build"))
    snapshot,copies=seed(work);source_hash=hashlib.sha256(snapshot.read_bytes()).digest()
    profile=work/"candidate";driver=life.build_quit_driver(work)
    subprocess.run([exe,"-profile",profile,"-import-copy",snapshot,"-import-audio",copies],check=True)
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    live=life.Instance(app,profile,[]);target=f"pid:{live.pid}";window=[]
    def tree(query):
        return life.orca_ui("get-app-state","--app",target,*window,"--query",query,
                            "--no-screenshot")["snapshot"]["treeText"]
    def element(kind,label):
        m=re.search(r"(?m)^\s*(\d+) "+kind+r"(?: \(settable\))? "+re.escape(label)+r"(?:[,\s]|$)",tree(label))
        return m.group(1) if m else None
    def click(label):
        index=life.wait(lambda:element("(?:toggle )?button",label),"history button "+label)
        life.orca_ui("click","--app",target,*window,"--element-index",index,"--no-screenshot")
    def detail(expected):
        return life.wait(lambda:expected in tree("歷史文字"),"expected text in selected detail")
    def search(q):
        index=life.wait(lambda:element("(?:search (?:field|text field)|text field|text entry area)","搜尋歷史"),"history search field")
        life.orca_ui("set-value","--app",target,*window,"--element-index",index,"--value",q,"--no-screenshot")
    def shown_status(label):
        return life.wait(lambda:label in tree("歷史狀態"),"expected history action status")
    def open_history():
        nonlocal window
        window=[];click("查看歷史")
        result=life.orca_ui("wait","--app",target,"--window-title","SpeakSlow 3 · 歷史","--timeout","10000")
        window=["--window-id",str(result["windows"][0]["id"])]
    def close_history():
        index=life.wait(lambda:re.search(r"(?m)^\s*(\d+) close button(?:\s|$)",tree("close button")),"close history").group(1)
        life.orca_ui("click","--app",target,*window,"--element-index",index,"--no-screenshot")
    try:
        open_history()
        detail("重辨前定稿");click("辨識原文");detail("重辨前原文");click("定稿");detail("重辨前定稿")
        before=life.query(profile,"SELECT audio_path FROM transcriptions WHERE id=120")[0][0]
        click("重新辨識")
        def retried():
            row=life.query(profile,"SELECT text,raw_text,processed_text,audio_path FROM transcriptions WHERE id=120")[0]
            return row if row[0]!="重辨前定稿" else None
        row=life.wait(retried,"native retry updates the selected row",30)
        assert row[1] and row[2] is None and row[3]==before
        detail(row[0]);click("辨識原文");detail(row[1])
        assert life.query(profile,"SELECT count(*) FROM transcriptions")==[(120,)]
        assert life.query(profile,"SELECT job_id,transcription_id FROM recording_commits")==[("existing-v2",120)]
        row_element=life.wait(lambda:re.search(r"(?m)^\s*(\d+) table row [^\n]*播放驗收",tree("播放驗收")),"second visible row").group(1)
        life.orca_ui("click","--app",target,*window,"--element-index",row_element,"--no-screenshot")
        detail("播放驗收")
        click("下一頁");detail("定稿 070");click("下一頁");detail("定稿 020");click("上一頁");detail("定稿 070")
        search("older_needle%_");detail("早期驗收定稿");click("辨識原文");detail("Older_Needle%_留存")
        assert "disabled" in tree("播放錄音") and "disabled" in tree("重新辨識")
        search("播放驗收");detail("播放驗收")
        click("播放錄音");shown_status("播放中");click("停止播放");shown_status("已停止播放")
        click("播放錄音");shown_status("播放完畢")
        media=Path(life.query(profile,"SELECT audio_path FROM transcriptions WHERE id=119")[0][0])
        offline=media.with_suffix(".offline")
        assert media.parent==profile/"imported-audio"
        media.rename(offline)
        try:
            click("播放錄音");shown_status("無法開啟這筆錄音")
        finally:
            offline.rename(media)
        search("長錄音驗收");detail("長錄音驗收")
        path=life.query(profile,"SELECT audio_path FROM transcriptions WHERE id=118")[0][0]
        def audio_is_open():
            return subprocess.run(["lsof","-n","-P","-a","-p",str(live.pid),"-Ff",path],
                                  capture_output=True,timeout=5).returncode==0
        memory={"before":usage.usage(live.pid)["footprint_bytes"],"playing":[]}
        click("播放錄音");shown_status("播放中")
        assert audio_is_open()
        for _ in range(10):
            memory["playing"].append(usage.usage(live.pid)["footprint_bytes"])
            time.sleep(.2)
        close_history();life.wait(lambda:not audio_is_open(),"closing history releases playing file")
        memory["after_close"]=usage.usage(live.pid)["footprint_bytes"]
        open_history();search("長錄音驗收");detail("長錄音驗收")
        click("重新辨識")
        def recognizer():
            return next((p for p,(parent,cmd) in life.processes().items() if parent==live.pid and
                        cmd==str(app/"Contents/Resources/apple-speech")),None)
        helper=life.wait(recognizer,"selected long recording started native retry")
        close_history()
        life.wait(lambda:helper not in life.processes(),"close cancels the history-owned recognizer",5)
        life.wait(lambda: "text 已取消重新辨識" in life.orca_ui("get-app-state","--app",target,
                  "--query","已取消重新辨識","--no-screenshot")["snapshot"]["treeText"],"cancelled retry status")
        assert life.query(profile,"SELECT text FROM transcriptions WHERE id=118")==[("長錄音驗收",)]
        assert hashlib.sha256(snapshot.read_bytes()).digest()==source_hash
        report={"host_sha256":hashlib.sha256(exe.read_bytes()).hexdigest(),"records":120,
            "raw_and_final_read_back":True,"row_selected_in_table":True,"three_pages":True,"literal_search_beyond_first_100":True,
            "legacy_processed_text_visible":True,"retry_updated_selected_row":120,"original_receipts":1,"final_receipts":1,
            "legacy_44100hz_stereo_aiff_retried":True,"missing_audio_reported":True,"no_audio_actions_disabled":True,
            "silent_clip_play_stop_finish":True,"close_released_30min_playback_fd":True,"close_cancelled_selected_retry":True,"initial_playback_footprint_bytes":memory,"source_snapshot_unchanged":True}
        live.terminate(driver)
    finally:
        live.cleanup()
    path=work/"results.json";path.write_text(json.dumps(report,indent=2)+"\n");print(path)

if __name__=="__main__":main()
