"""Round-trip synthetic dictionary files via the packaged window and v2's original IPC handlers."""
import argparse
import csv
from hashlib import sha256
import importlib.util
import json
import os
from pathlib import Path
import re
import sqlite3
import subprocess
import tempfile
import time

ROOT=Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location("learning",ROOT/"scripts/test-mac-learning.py")
learning=importlib.util.module_from_spec(spec)
spec.loader.exec_module(learning)
life=learning.life

V2=learning.V2_STORE+"""
const filename=process.argv[4],bundle='com.fixture.editor';
const handlers={};
const electron={ipcMain:{handle:(name,fn)=>{handlers[name]=fn}},dialog:{
 showOpenDialog:async()=>({filePaths:[filename]}),showSaveDialog:async()=>({filePath:filename})}};
const Module=require('module'),load=Module._load;
Module._load=function(id,...rest){return id==='electron'?electron:load.call(this,id,...rest)};
require(root+'/src/helpers/ipc/dictionary')({databaseManager:db,learningManager:learner,logger:{error:()=>{}}});
(async()=>{
 db.createTables();
 if(mode==='base'){
  db.setSetting('hotkey_enabled',{'typeless-recording':false,'copy-last':false});
  db.setSetting('enable_ai_optimization',false);db.setSetting('save_audio',false);
  db.addDictionaryEntry('既有','原先詞');
 }else if(mode==='seed'){
  db.addDictionaryEntry('測試','全域驗收');
  const off=db.addDictionaryEntry('停用詞','保留值');db.updateDictionaryEntry(off.lastInsertRowid,{enabled:false});
  learner.addCandidate({original:'測試',replacement:'專用詞'},bundle);
  learner.decide(learner.queue()[0].id,'approve','app');
 }else if(mode==='export'){
  check((await handlers['export-dictionary']()).success)
 }else{
  const result=await handlers['import-dictionary'](null,'merge');check(result.success && result.imported===3);
  check(db.getDictionaryEntries().find(r=>r.original==='停用詞').enabled===0);
  check(learner.apply('測試',bundle).text===(mode==='read-json'?'專用詞':'全域驗收'));
  check(learner.apply('測試','').text==='全域驗收');
 }
 db.db.close()
})().catch(()=>{process.exitCode=1});
"""

def run(app,modules,work):
    env=dict(os.environ,NODE_PATH=str(modules))
    def legacy(path,mode,file=""):
        subprocess.run(["node","--disable-warning=ExperimentalWarning","-e",V2,ROOT,path,mode,file],
                       cwd=work,env=env,check=True,capture_output=True)
    seed=work/"v2.sqlite"; v2json=work/"v2.json";v2csv=work/"v2.csv"
    legacy(seed,"seed");legacy(seed,"export",v2json);legacy(seed,"export",v2csv)
    sources={p:sha256(p.read_bytes()).digest() for p in (seed,v2json,v2csv)}
    base=work/"base.snapshot";profile=work/"profile"
    legacy(base,"base");sources[base]=sha256(base.read_bytes()).digest()
    exe=app/"Contents/MacOS/SpeakSlow"
    subprocess.run([exe,"-profile",profile,"-import-copy",base],check=True,capture_output=True)
    driver=life.build_quit_driver(work)
    def open_view(instance):
        ui=learning.retention.Controls(instance)
        ui.open("寫作設定","SpeakSlow 3 · 寫作設定")
        tab=re.search(r"(?m)^\s*(\d+) (?:radio button|tab|button) [^\n]*字典檔案",ui.tree("字典檔案"))
        assert tab
        life.orca_ui("click","--app",ui.app,*ui.window,"--element-index",tab.group(1),"--no-screenshot")
        return ui
    def globals():
        return life.query(profile,"SELECT original,replacement,category,enabled FROM dictionary ORDER BY id")
    live=learning.retention.session.launch(app,profile,[])
    try:
        ui=open_view(live)
        def status(text):ui.shows("字典檔案狀態",text)
        ui.field("匯入字典來源",v2json);ui.click("合併詞條");status("已匯入 2 筆全域、1 筆 App")
        initial=globals();assert len(initial)==3
        ui.click("合併詞條");status("同一 App 已有相同辨識詞")
        assert globals()==initial
        ui.field("匯入字典來源",v2csv);ui.click("合併詞條");status("略過 2 筆重複全域詞")
        for ext in ("json","csv"):
            dest=work/("new."+ext)
            ui.field("匯出字典目的",dest);ui.click("匯出字典");status("已匯出 3 筆全域")
            legacy(work/("v2-read-"+ext+".sqlite"),"read-"+ext,dest)
            if ext=="csv":status("略過 1 筆 App 詞條")
        dest=work/"new.csv"
        ui.click("匯出字典");status("目的檔案已存在")
        dest.write_bytes(b"updated by fixture")
        ui.click("確認覆寫檔案");status("已變更")
        assert dest.read_bytes()==b"updated by fixture"
        ui.click("匯出字典");status("目的檔案已存在");ui.click("確認覆寫檔案");status("已匯出 3 筆全域")
        assert dest.read_text().startswith("原始詞彙,替換為,分類,啟用")
        replacement=work/"replacement.json"
        def replace_source(term):
            replacement.write_text(json.dumps([dict(original="測試",replacement=term,enabled=True)],ensure_ascii=False))
        replace_source("新詞甲")
        ui.field("匯入字典來源",replacement);ui.click("取代全域詞條");status("將移除 3 筆全域")
        assert globals()==initial
        ui.click("取消");status("已取消確認");assert globals()==initial
        ui.click("取代全域詞條");status("將移除 3 筆全域")
        replace_source("檔案驗收")
        ui.click("確認取代全域");status("已變更");assert globals()==initial
        ui.click("取代全域詞條");status("將移除 3 筆全域")
        with sqlite3.connect(profile/"candidate.sqlite3") as c:
            c.execute("UPDATE dictionary SET category='fixture' WHERE original='既有'")
        ui.click("確認取代全域");status("已變更");assert len(globals())==3
        ui.click("取代全域詞條");status("將移除 3 筆全域");ui.click("確認取代全域");status("已匯入 1 筆全域")
        assert globals()==[("測試","檔案驗收","",1)]
        rules=json.loads(life.query(profile,"SELECT value FROM settings WHERE key='scoped_dictionary_rules_v1'")[0][0])["rules"]
        assert len(rules)==1 and rules[0]["scope"]["bundleId"]=="com.fixture.editor" and rules[0]["revision"]==1 and rules[0]["source"]=="import"
        large=work/"large.json"
        with large.open("wb") as f:
            f.write(b"[")
            chunk=b'{"original":"fixture","replacement":"example"},'
            for _ in range(250):f.write(chunk*1000)
            f.write(b'{"original":"last","replacement":"example"}]')
        ui.field("匯入字典來源",large)
        # Retain the write lock on this synthetic database until Cancel is
        # delivered. A fast machine can otherwise finish before the UI click.
        with sqlite3.connect(profile/"candidate.sqlite3") as hold:
            hold.execute("BEGIN IMMEDIATE")
            ui.click("合併詞條");status("正在處理字典檔案")
            ui.click("取消")
            hold.rollback()
        status("已取消字典檔案操作")
        assert globals()==[("測試","檔案驗收","",1)]
        with sqlite3.connect(profile/"candidate.sqlite3") as hold:
            hold.execute("BEGIN IMMEDIATE")
            ui.click("合併詞條");status("正在處理字典檔案")
            live.terminate(driver)
            hold.rollback()
    finally:live.cleanup()
    assert globals()==[("測試","檔案驗收","",1)]
    wav=work/"voice.wav"
    subprocess.run(["say","-v","Meijia (中文（台灣）)","-o",wav,"--data-format=LEI16@16000"],
                   input="今天要做語音測試，這是一個測試。".encode(),check=True)
    live=learning.retention.session.launch(app,profile,[wav])
    try:
        rows=life.wait(lambda:life.query(profile,"SELECT raw_text,text FROM transcriptions"),"file entry committed")
        assert len(rows)==1 and rows[0][0] and "檔案驗收" in rows[0][1]
        assert life.query(profile,"SELECT count(*) FROM recording_commits")==[(1,)]
        live.terminate(driver)
    finally:live.cleanup()
    # Observe the active profile's actual SQLite rollback journal during a
    # confirmed replacement. Only this newly launched fixture PID is stopped.
    bulk=work/"crash-replace.json"
    with bulk.open("wb") as f:
        row=b'{"original":"bulk","replacement":"'+b'x'*384+b'"},'
        f.write(b"[")
        for _ in range(200): f.write(row*1000)
        f.write(b'{"original":"last","replacement":"done"}]')
    with sqlite3.connect(profile/"candidate.sqlite3") as c:
        assert c.execute("PRAGMA journal_mode=DELETE").fetchone()[0]=="delete"
    live=learning.retention.session.launch(app,profile,[])
    try:
        ui=open_view(live)
        ui.field("匯入字典來源",bulk);ui.click("取代全域詞條")
        life.wait(lambda:"匯入 200001 筆全域" in ui.tree("字典檔案狀態"),"large replace preview",60)
        journal=profile/"candidate.sqlite3-journal"
        assert not journal.exists() and globals()==[("測試","檔案驗收","",1)]
        ui.click("確認取代全域")
        deadline=time.monotonic()+60
        journal_bytes=0
        while time.monotonic()<deadline:
            try:journal_bytes=journal.stat().st_size
            except FileNotFoundError:pass
            if journal_bytes>=512:break
            time.sleep(.005)
        assert journal_bytes>=512, "did not observe active main-database transaction"
        live.terminate(driver,abrupt=True)
    finally:live.cleanup()
    reopened=learning.retention.session.launch(app,profile,[])
    try:
        assert globals()==[("測試","檔案驗收","",1)]
        assert life.query(profile,"PRAGMA integrity_check")==[("ok",)]
        assert life.query(profile,"SELECT count(*) FROM transcriptions")==[(1,)]
        assert life.query(profile,"SELECT count(*) FROM recording_commits")==[(1,)]
        current=json.loads(life.query(profile,"SELECT value FROM settings WHERE key='scoped_dictionary_rules_v1'")[0][0])["rules"]
        assert current==rules
        ui=open_view(reopened)
        complex_file=work/"complex.csv"
        complex_row=['含,"符號"','第一行\r\n第二"行','類,別','否']
        with complex_file.open("w",encoding="utf-8",newline="") as f:
            writer=csv.writer(f)
            writer.writerow(["原始詞彙","替換為","分類","啟用"])
            writer.writerow(complex_row)
            writer.writerow(["省略","","","是"])
        sources[complex_file]=sha256(complex_file.read_bytes()).digest()
        ui.field("匯入字典來源",complex_file);ui.click("合併詞條");status("已匯入 2 筆全域")
        dest=work/"complex-roundtrip.csv"
        ui.field("匯出字典目的",dest);ui.click("匯出字典");status("已匯出 3 筆全域")
        with dest.open(encoding="utf-8",newline="") as f:
            entries=list(csv.reader(f))
            assert complex_row in entries and ["省略","","","是"] in entries
        ui.field("匯入字典來源",dest);ui.click("取代全域詞條");status("將移除 3 筆全域")
        ui.click("確認取代全域");status("已匯入 3 筆全域")
        assert tuple(complex_row[:3]+[0]) in globals() and ("省略","","",1) in globals()
        reopened.terminate(driver)
    finally:reopened.cleanup()
    assert all(sha256(p.read_bytes()).digest()==h for p,h in sources.items())
    return dict(binary_sha256=sha256(exe.read_bytes()).hexdigest(),v2_json_csv_imported=True,v2_read_both_exports=True,
                csv_reported_excluded_app_rules=1,disabled_term_retained=True,conflict_atomic=True,
                reviewed_export_target_protected=True,changed_source_and_global_state_refused=True,
                replace_then_cancel_unchanged=True,scoped_rule_preserved_by_replace=True,
                cancel_and_quit_after_work_started=True,original_files_unchanged=True,
                crash_during_main_write_journal_bytes=journal_bytes,crash_reopened_original_dictionary_and_history=True,
                reopened_file_used_imported_term=True,history_rows=1,receipts=1,
                quoted_csv_crlf_and_empty_replacement_preserved=True,system_file_pickers_exercised=False)

if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app",type=Path,required=True)
    parser.add_argument("--legacy-node-modules",type=Path,required=True)
    args=parser.parse_args()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="dictionary-files-",dir=ROOT/"out/v3-build") as tmp:
        print(json.dumps(run(args.app.resolve(),args.legacy_node_modules.resolve(),Path(tmp)),indent=2))
