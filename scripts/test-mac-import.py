"""Import a synthetic v2 snapshot and media using the packaged app's controls."""
import argparse
from contextlib import closing
from hashlib import sha256
import importlib.util
import json
from pathlib import Path
import re
import os
import shutil
import sqlite3
import subprocess
import tempfile
import wave

ROOT=Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location("session",ROOT/"scripts/test-mac-session-result.py")
session=importlib.util.module_from_spec(spec)
spec.loader.exec_module(session)
life=session.life

def run(app,work):
    probe=work/"probe"
    subprocess.run(["xcrun","clang","-fobjc-arc","-framework","Cocoa","-framework","Carbon","-framework","ApplicationServices",
                    ROOT/"scripts/mac-shortcut-probe.m",ROOT/"desktop/shortcut_darwin.m",ROOT/"desktop/accelerator_darwin.m",
                    "-o",probe],check=True)
    def available(key):
        rc=subprocess.run([probe,key]).returncode
        assert rc in (0,2)
        return rc==0
    record_key=next(k for k in ("f8","f9","f10") if available(k))
    copy_key=next(k for k in ("CommandOrControl+Shift+F15","Alt+Shift+F16","Command+F17") if available(k))
    shortcuts={"typeless_trigger":record_key, "custom_hotkeys":{"copy-last":copy_key},
               "hotkey_enabled":{"typeless-recording":True,"copy-last":True}}
    media=work/"copies";media.mkdir()
    pending=work/"recovery"/"recordings";pending.mkdir(parents=True)
    wav=media/"rec.wav"
    with wave.open(str(wav),"wb") as f:
        f.setparams((1,2,16000,32000,"NONE","not compressed"));f.writeframes(bytes(64000))
    for ident in ("interrupted","discarded","committed"):
        (pending/(ident+".json")).write_text(json.dumps({"id":ident,"discard":ident=="discarded"}))
        (pending/(ident+".wav.part")).write_bytes(wav.read_bytes())
    # Create a coherent synthetic DB/WAL pair while the fixture writer is idle.
    # Only the private working copies are opened by the system backup tool.
    fixture=work/"fixture.db"
    source=work/"provided";source.mkdir()
    provided=source/"copied.snapshot"
    with sqlite3.connect(fixture) as db:
        assert db.execute("PRAGMA journal_mode=WAL").fetchone()[0]=="wal"
        db.execute("PRAGMA wal_autocheckpoint=0")
        db.executescript("""
        CREATE TABLE transcriptions(id INTEGER PRIMARY KEY,text TEXT,raw_text TEXT,processed_text TEXT,
          confidence REAL,language TEXT,duration REAL,file_size INTEGER,audio_path TEXT,created_at DATETIME,updated_at DATETIME);
        CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME);
        CREATE TABLE dictionary(id INTEGER PRIMARY KEY,original TEXT,replacement TEXT,category TEXT,enabled INTEGER,created_at DATETIME);
        CREATE TABLE recording_commits(job_id TEXT PRIMARY KEY,transcription_id INTEGER);
        PRAGMA wal_checkpoint(TRUNCATE);
        INSERT INTO transcriptions(id,text,raw_text,audio_path) VALUES(1,'合成匯入定稿','合成原文','/old/audio/rec.wav');
        INSERT INTO dictionary VALUES(1,'固定詞','合成詞','測試',1,CURRENT_TIMESTAMP);
        INSERT INTO recording_commits VALUES('committed',1);
        """)
        values={**shortcuts,"paste_after_transcription":False}
        db.executemany("INSERT INTO settings(key,value) VALUES(?,?)",[(k,json.dumps(v)) for k,v in values.items()])
        db.commit()
        shutil.copyfile(fixture,provided)
        provided_wal=Path(str(provided)+"-wal")
        shutil.copyfile(Path(str(fixture)+"-wal"),provided_wal)
    provided_hashes={p:sha256(p.read_bytes()).digest() for p in (provided,provided_wal)}
    with sqlite3.connect(provided.as_uri()+"?mode=ro&immutable=1",uri=True) as main_only:
        assert main_only.execute("SELECT count(*) FROM transcriptions").fetchone()==(0,)
    refused=work/"incomplete"
    attempt=subprocess.run([app/"Contents/MacOS/SpeakSlow","-import-copy",provided,"-profile",refused],capture_output=True)
    assert attempt.returncode!=0 and not refused.exists()
    private=work/"private-backup";private.mkdir(mode=0o700)
    shutil.copyfile(provided,private/"copy.db")
    shutil.copyfile(provided_wal,private/"copy.db-wal")
    subprocess.run(["/usr/bin/sqlite3","-bail","copy.db",".backup legacy.snapshot"],cwd=private,check=True,capture_output=True)
    snapshot=private/"legacy.snapshot"
    assert all(sha256(p.read_bytes()).digest()==digest for p,digest in provided_hashes.items())
    inputs=[provided,provided_wal,snapshot,wav,*pending.iterdir()]
    digests={p:sha256(p.read_bytes()).digest() for p in inputs}
    driver=life.build_quit_driver(work)
    origin=work/"original";dest=work/"imported"
    seed=session.launch(app,origin,[])
    try:seed.terminate(driver)
    finally:seed.cleanup()
    with sqlite3.connect(origin/"candidate.sqlite3") as db:
        db.executemany("INSERT OR REPLACE INTO settings(key,value) VALUES(?,?)",[(k,json.dumps(v)) for k,v in shortcuts.items()])
    original=session.launch(app,origin,[]);child=None
    try:
        pid=f"pid:{original.pid}";window=[]
        def tree(label):
            return life.orca_ui("get-app-state","--app",pid,*window,"--query",label,"--no-screenshot")["snapshot"]["treeText"]
        def index(label,kind):
            match=re.search(r"(?m)^\s*(\d+) "+kind+r"(?: \(settable\))? "+re.escape(label)+r"(?:[,\s]|$)",tree(label))
            return match.group(1) if match else None
        def click(label):
            n=life.wait(lambda:index(label,"(?:toggle )?button"),"button "+label)
            life.orca_ui("click","--app",pid,*window,"--element-index",n,"--no-screenshot")
        def field(label,value):
            n=life.wait(lambda:index(label,"(?:text field|text entry area)"),"field "+label)
            life.orca_ui("set-value","--app",pid,*window,"--element-index",n,"--value",str(value),"--no-screenshot")
        def show_window(title):
            nonlocal window
            found=life.orca_ui("wait","--app",pid,"--window-title",title,"--timeout","12000")["windows"][0]
            window=["--window-id",str(found["id"])]
        def status(text):
            life.wait(lambda:text in tree("資料匯入狀態"),"expected import result")
        assert not available(record_key) and not available(copy_key)
        click("資料匯入");show_window("SpeakSlow 3 · 資料匯入")
        field("歷史快照",snapshot);field("目的資料夾",dest)
        click("匯入複本");status("請提供分離的音檔複本")
        assert not dest.exists() and not list(work.glob(".v3-import-*"))
        field("音檔複本",media);field("中斷錄音複本",pending.parent)
        click("匯入複本");status("2 筆歷史、1 個詞條、4 項設定、2 個音檔；其中 1 筆為中斷救援")
        assert life.query(dest,"SELECT job_id FROM recording_commits ORDER BY job_id")==[("committed",),("interrupted",)]
        recorded=Path(life.query(dest,"SELECT audio_path FROM transcriptions WHERE id=1")[0][0])
        assert recorded.parent==dest/"imported-audio" and recorded.read_bytes()==wav.read_bytes()
        assert life.query(dest,"SELECT original,replacement FROM dictionary")==[("固定詞","合成詞")]
        click("匯入複本");status("新資料夾")
        click("開啟目的資料夾的候選")
        child=life.Instance.started_by_app(app,dest)
        pid=f"pid:{child.pid}";window=[];show_window("SpeakSlow 3 · 語音輸入")
        assert life.ui_status(child.pid,"就緒")
        assert not available(record_key) and not available(copy_key)
        assert index("複製快捷鍵…","button")
        n=life.wait(lambda:index("啟用錄音快捷鍵","checkbox"),"imported shortcut switch")
        life.orca_ui("click","--app",pid,*window,"--element-index",n,"--no-screenshot")
        assert available(record_key)
        assert life.query(origin,"SELECT value FROM settings WHERE key='hotkey_enabled'")==[(json.dumps(shortcuts["hotkey_enabled"]),)]
        click("查看歷史");show_window("SpeakSlow 3 · 歷史")
        n=life.wait(lambda:re.search(r"(?m)^\s*(\d+) table row [^\n]*合成匯入定稿",tree("合成匯入定稿")),"imported history row").group(1)
        life.orca_ui("click","--app",pid,*window,"--element-index",n,"--no-screenshot")
        life.wait(lambda:"合成匯入定稿" in tree("歷史文字"),"copied final text")
        click("辨識原文");life.wait(lambda:"合成原文" in tree("歷史文字"),"copied baseline")
        window=[];show_window("SpeakSlow 3 · 語音輸入")
        n=life.wait(lambda:index("輸入到目標欄位","checkbox"),"imported output switch")
        life.orca_ui("click","--app",pid,*window,"--element-index",n,"--no-screenshot")
        assert life.query(dest,"SELECT value FROM settings WHERE key='paste_after_transcription'")==[("true",)]
        child.terminate(driver)
        pid=f"pid:{original.pid}";window=[];show_window("SpeakSlow 3 · 語音輸入")
        life.wait(lambda: not available(record_key),"original shortcut reacquired")
        assert not available(copy_key)
        click("查看歷史");show_window("SpeakSlow 3 · 歷史")
        life.wait(lambda:"尚無紀錄" in tree("歷史狀態"),"original history restored")
        assert life.query(origin,"SELECT count(*) FROM transcriptions")==[(0,)]
        assert life.query(origin,"SELECT value FROM settings WHERE key='paste_after_transcription'")==[]
        assert all(sha256(p.read_bytes()).digest()==value for p,value in digests.items())
        original.terminate(driver)
        assert available(record_key) and available(copy_key)
        # Explicitly opening a snapshot in Finder routes to the form, without importing it.
        opened=session.launch(app,work/"open-entry",[snapshot])
        try:
            pid=f"pid:{opened.pid}";window=[];show_window("SpeakSlow 3 · 資料匯入")
            assert str(snapshot) in tree("歷史快照")
            assert life.query(work/"open-entry","SELECT count(*) FROM transcriptions")==[(0,)]
            opened.terminate(driver)
        finally:opened.cleanup()
        tts=work/"synthetic.wav"
        subprocess.run(["say","-v","Eddy (中文（台灣）)","-o",tts,"--data-format=LEI16@16000","驗證匯入後的語音辨識。"],check=True)
        again=session.launch(app,dest,[tts])
        try:
            life.wait(lambda:life.ui_status(again.pid,"音檔已存入歷史"),"new transcription after reopening import")
            assert life.query(dest,"SELECT count(*) FROM recording_commits")==[(3,)]
            assert life.query(dest,"SELECT count(*) FROM transcriptions WHERE id>2 AND length(raw_text)>0")==[(1,)]
            again.terminate(driver)
        finally:again.cleanup()
        assert all(sha256(p.read_bytes()).digest()==value for p,value in digests.items())
        # Enough small, independent names to exercise real cancellation after
        # the first staged copy. Hard links keep synthetic source bytes small.
        batch=work/"batch.snapshot"
        shutil.copyfile(snapshot,batch)
        many=work/"many-media";many.mkdir()
        shutil.copyfile(wav,many/"rec.wav")
        small=many/"silence.wav"
        with wave.open(str(small),"wb") as f:
            f.setparams((1,2,16000,1,"NONE","not compressed"));f.writeframes(bytes(2))
        with closing(sqlite3.connect(batch)) as db, db:
            for i in range(4096):
                name=f"sample-{i}.wav"
                os.link(small,many/name)
                db.execute("INSERT INTO transcriptions(text,audio_path) VALUES('測試',?)",("/old/"+name,))
        assert not Path(str(batch)+"-wal").exists()
        batch_digest=sha256(batch.read_bytes()).digest()
        waiting=session.launch(app,work/"cancel-origin",[batch])
        try:
            pid=f"pid:{waiting.pid}";window=[];show_window("SpeakSlow 3 · 資料匯入")
            partial=work/"cancel-destination"
            field("目的資料夾",partial);field("音檔複本",many)
            for quit_app in (False,True):
                click("匯入複本");status("正在匯入，已複製")
                if quit_app:
                    waiting.terminate(driver)
                else:
                    click("取消匯入");status("匯入已取消")
                assert not partial.exists() and not list(work.glob(".v3-import-*"))
                assert sha256(batch.read_bytes()).digest()==batch_digest
        finally:waiting.cleanup()
        crashed=session.launch(app,work/"crash-origin",[batch])
        try:
            pid=f"pid:{crashed.pid}";window=[];show_window("SpeakSlow 3 · 資料匯入")
            partial=work/"crash-destination"
            field("目的資料夾",partial);field("音檔複本",many)
            click("匯入複本");status("正在匯入，已複製")
            crashed.terminate(driver,abrupt=True)
        finally:crashed.cleanup()
        assert not partial.exists() and any(d.is_dir() for d in work.glob(".v3-import-*"))
        retry=session.launch(app,work/"crash-origin",[snapshot])
        try:
            pid=f"pid:{retry.pid}";window=[];show_window("SpeakSlow 3 · 資料匯入")
            field("目的資料夾",partial);field("音檔複本",media)
            click("匯入複本");status("已重新處理前次中斷匯入")
            assert life.query(partial,"SELECT count(*) FROM transcriptions")==[(1,)]
            assert not list(work.glob(".v3-import-*"))
            assert sorted(f.name for f in (partial/"imported-audio").iterdir())==["rec.wav"]
            retry.terminate(driver)
        finally:retry.cleanup()
        assert sha256(batch.read_bytes()).digest()==batch_digest
        return dict(crash_before_publish_retried_same_destination=True, orphan_copies_reclaimed=True, wal_only_row_included=True, raw_sidecar_pair_rejected=True, snapshot_file_entry=True, cancel_and_quit_after_copy_started=True, new_recording_after_reopen=True, receipts_after_new_file=3, missing_media_no_publication=True, existing_destination_rejected=True, imported_rows=2,
                    saved_audio_files=2, recovered_rows=1, all_source_files_unchanged=True,
                    second_packaged_instance_opened=True, imported_raw_and_final_visible=True,
                    recording_shortcut_handoff_and_return=True, copy_shortcut_reacquired=True, changes_isolated=True, rollback_original_history_rows=0)
    finally:
        if child is not None:child.cleanup()
        original.cleanup()

if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__);parser.add_argument("--app",type=Path,required=True)
    args=parser.parse_args()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="import-ui-",dir=ROOT/"out/v3-build") as temp:
        print(json.dumps(run(args.app.resolve(), Path(temp)),indent=2))
