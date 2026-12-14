"""Maintain imported synthetic v2 rules in the packaged Mac dictionary tab."""
import argparse
from hashlib import sha256
import importlib.util
import json
import os
from pathlib import Path
import re
import sqlite3
import subprocess
import tempfile

ROOT=Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location("learning",ROOT/"scripts/test-mac-learning.py")
learning=importlib.util.module_from_spec(spec)
spec.loader.exec_module(learning)
life=learning.life

V2=learning.V2_STORE+"""
const editor='com.fixture.editor', other='com.fixture.other';
if(mode==='seed'){
 db.createTables(); db.setSetting('hotkey_enabled',{'typeless-recording':false,'copy-last':false});
 db.setSetting('enable_ai_optimization',false); db.setSetting('save_audio',false);
 db.addDictionaryEntry('測試','通用詞');
 for(let n=0;n<55;n++){db.addDictionaryEntry('頁碼'+String(n).padStart(2,'0'),'測試項目',n===54?'字面%_':'合成')}
 for(const [original,replacement,bundle] of [['測試','專用甲',editor],['測試','專用乙',other],['衝突','另一詞',editor]]){
  learner.addCandidate({original,replacement},bundle);
  learner.decide(learner.queue().find(c=>c.state==='pending').id,'approve','app');
 }
}else{
 const expected=JSON.parse(mode);
 check(learner.apply('測試',editor).text===expected.editor);
 check(learner.apply('測試',other).text==='專用乙');
 check(learner.apply('測試','').text===expected.global);
 check(learner.undoStore().length===expected.receipts);
 const rule=learner.rules().find(r=>r.scope.bundleId===editor&&r.original==='測試');
 if(expected.revision===null)check(!rule);
 else check(rule.revision===expected.revision);
 if(expected.revision>1){
  let reason='';
  try{learner.undo(learner.queue().find(c=>c.original==='測試'&&c.bundleId===editor).id)}
  catch(e){reason=e.message}
  check(reason==='undo_conflict');
 }
}
db.db.close();
"""

def run(app,modules,work):
    env=dict(os.environ,NODE_PATH=str(modules))
    def legacy(path,mode):
        subprocess.run(["node","--disable-warning=ExperimentalWarning","-e",V2,ROOT,path,mode],
                       cwd=work,env=env,check=True,capture_output=True)
    snap=work/"synthetic.snapshot"
    legacy(snap,"seed")
    before=sha256(snap.read_bytes()).hexdigest()
    profile=work/"profile"
    exe=app/"Contents/MacOS/SpeakSlow"
    subprocess.run([exe,"-profile",profile,"-import-copy",snap],check=True,capture_output=True)
    dbpath=profile/"candidate.sqlite3"
    def oracle(editor,global_value,receipts,rev):
        with tempfile.TemporaryDirectory(dir=work) as d:
            saved=Path(d)/"check.sqlite"
            with sqlite3.connect(dbpath) as c:
                c.execute("VACUUM INTO ?",(str(saved),))
            legacy(saved,json.dumps({"editor":editor,"global":global_value,"receipts":receipts,"revision":rev}))
    driver=life.build_quit_driver(work)
    live=learning.retention.session.launch(app,profile,[])
    try:
        ui=learning.retention.Controls(live)
        ui.open("寫作設定","SpeakSlow 3 · 寫作設定")
        tab=re.search(r"(?m)^\s*(\d+) (?:radio button|tab|button) [^\n]*替換字典",ui.tree("替換字典"))
        assert tab
        life.orca_ui("click","--app",ui.app,*ui.window,"--element-index",tab.group(1),"--no-screenshot")
        def select(label,bundle):
            def match():
                exact=re.compile(r"(?<!\w)"+re.escape(label)+r"(?!\w)")
                rows=[s for s in ui.tree(label).splitlines() if "table row" in s and exact.search(s) and bundle in s]
                return re.search(r"(\d+) table row ",rows[0]) if len(rows)==1 else None
            row=life.wait(match,"specific synthetic dictionary row")
            life.orca_ui("click","--app",ui.app,*ui.window,"--element-index",row.group(1),"--no-screenshot")
        def status(s):
            ui.shows("字典狀態",s)
        def search(text):
            index=ui.index("搜尋字典","(?:search (?:field|text field)|text field|text entry area)")
            life.orca_ui("set-value","--app",ui.app,*ui.window,"--element-index",index,"--value",text,"--no-screenshot")
            ui.click("搜尋")
        status("第 1 至 50 筆")
        ui.click("下一頁");status("第 51 至 56 筆")
        ui.click("上一頁");status("第 1 至 50 筆")
        search("%_");status("第 1 至 1 筆");select("頁碼54","所有 App")
        search("");status("第 1 至 50 筆")
        oracle("專用甲","通用詞",3,1)
        select("測試","所有 App")
        ui.field("替換文字","全域驗收")
        ui.click("儲存詞條");status("詞條已儲存")
        ui.click("新增全域詞條")
        ui.field("辨識詞","臨時");ui.field("替換文字","刪除用");ui.field("分類","合成")
        ui.click("儲存詞條");status("詞條已儲存")
        select("臨時","所有 App");ui.click("刪除詞條");ui.click("確認刪除");status("已刪除詞條")
        ui.click("App 專用詞條","radio button")
        select("測試","com.fixture.editor")
        ui.field("辨識詞","衝突");ui.click("儲存詞條");status("已有相同")
        ui.field("辨識詞","測試");ui.field("替換文字","專用修改")
        ui.click("啟用詞條","checkbox");ui.click("儲存詞條");status("詞條已儲存")
        oracle("全域驗收","全域驗收",3,2)
        select("測試","com.fixture.editor")
        ui.click("啟用詞條","checkbox");ui.click("儲存詞條");status("詞條已儲存")
        oracle("專用修改","全域驗收",3,3)
        select("測試","com.fixture.editor")
        with sqlite3.connect(dbpath) as c:
            raw=json.loads(c.execute("SELECT value FROM settings WHERE key='scoped_dictionary_rules_v1'").fetchone()[0])
            rule=next(r for r in raw["rules"] if r["original"]=="測試" and r["scope"]["bundleId"]=="com.fixture.editor")
            rule["replacement"]="另一修改";rule["revision"]+=1
            c.execute("UPDATE settings SET value=? WHERE key='scoped_dictionary_rules_v1'",(json.dumps(raw,ensure_ascii=False),))
        ui.click("刪除詞條");ui.click("確認刪除");status("詞條已變更")
        oracle("另一修改","全域驗收",3,4)
        ui.click("搜尋");select("測試","com.fixture.editor")
        with sqlite3.connect(dbpath) as c:
            c.execute("CREATE TRIGGER fixture_rollback BEFORE UPDATE ON settings WHEN OLD.key='scoped_dictionary_rules_v1' BEGIN SELECT RAISE(ABORT,'fixture');END")
        ui.click("刪除詞條");ui.click("確認刪除");status("字典未儲存")
        oracle("另一修改","全域驗收",3,4)
        with sqlite3.connect(dbpath) as c:c.execute("DROP TRIGGER fixture_rollback")
        ui.click("刪除詞條");ui.click("確認刪除");status("已刪除詞條")
        oracle("全域驗收","全域驗收",2,None)
        live.terminate(driver)
    finally:
        live.cleanup()
    wav=work/"voice.wav"
    subprocess.run(["say","-v","Meijia (中文（台灣）)","-o",wav,"--data-format=LEI16@16000"],
                   input="今天要做語音測試，這是一個測試。".encode(),check=True)
    live=learning.retention.session.launch(app,profile,[wav])
    try:
        rows=life.wait(lambda:life.query(profile,"SELECT raw_text,text FROM transcriptions"),"file committed")
        assert len(rows)==1 and rows[0][0] and "全域驗收" in rows[0][1]
        assert life.query(profile,"SELECT count(*) FROM recording_commits")==[(1,)]
        live.terminate(driver)
    finally:live.cleanup()
    assert sha256(snap.read_bytes()).hexdigest()==before
    return dict(binary_sha256=sha256(exe.read_bytes()).hexdigest(),source_snapshot_unchanged=True,
                global_add_edit_delete=True,paged_and_literal_search=True,scoped_edit_disable_enable_delete=True,same_name_other_app_preserved=True,
                v2_applied_after_each_change=True,old_undo_refused_after_edit=True,only_selected_receipt_deleted=True,
                stale_delete_refused=True,delete_write_failure_rolled_back=True,reopened_file_used_edited_global=True,
                history_rows=1,receipts=1,live_cross_app_input=False)

if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app",type=Path,required=True)
    parser.add_argument("--legacy-node-modules",type=Path,required=True)
    args=parser.parse_args()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="dictionary-",dir=ROOT/"out/v3-build") as tmp:
        print(json.dumps(run(args.app.resolve(),args.legacy_node_modules.resolve(),Path(tmp)),indent=2))
