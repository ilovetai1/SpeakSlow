"""Verify v2/v3 correction review and undo against isolated snapshots through the Mac window."""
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

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("retention", ROOT / "scripts/test-mac-audio-retention.py")
retention = importlib.util.module_from_spec(spec)
spec.loader.exec_module(retention)
life = retention.life

# Use v2's actual manager, schema, reads, writes and decisions. Node's built-in
# SQLite driver supplies the connection and better-sqlite3's transaction wrapper.
V2_STORE = """
const [root,path,mode]=process.argv.slice(1);
const Store=require(root+'/src/helpers/database');
const {CorrectionLearningManager}=require(root+'/src/helpers/correctionLearningManager');
const {DatabaseSync}=require('node:sqlite');
const db=new Store();db.db=new DatabaseSync(path);
db.db.transaction=fn=>()=>{db.db.exec('BEGIN IMMEDIATE');try{const r=fn();db.db.exec('COMMIT');return r}
 catch(e){db.db.exec('ROLLBACK');throw e}};
const learner=new CorrectionLearningManager(db);
const check=(ok)=>{if(!ok)throw Error('v2 fixture mismatch')};
"""

V2 = V2_STORE + """
const bundle='com.fixture.editor';
if(mode==='seed'){
 db.createTables();
 db.setSetting('hotkey_enabled',{'typeless-recording':false,'copy-last':false});
 db.setSetting('save_audio',false);
 db.setSetting('enable_ai_optimization',false);
 for(const [original,replacement,scope] of [['舊版全域','原先核准','global'],['舊版專用','原先詞庫','app'],
 ['測試','詞條驗收'],['批次','限定詞條'],['忽略用詞','忽略結果'],['即時變更','先前用字'],['同名規則','修改結果']]){
  learner.addCandidate({original,replacement},bundle);
  if(scope)learner.decide(learner.queue().find(c=>c.original===original).id,'approve',scope);
 }
 db.addDictionaryEntry('同名規則','原有規則');
} else {
 check(learner.apply('批次測試',bundle).text==='限定詞條詞條驗收');
 check(learner.apply('批次測試','com.fixture.other').text==='批次詞條驗收');
 for(const original of ['批次','測試']){
  const candidate=learner.queue().find(c=>c.original===original);
  check(candidate.state==='approved');learner.undo(candidate.id);
 }
 check(learner.apply('批次測試',bundle).text==='批次測試' && learner.undoStore().length===0);
}
db.db.close();
"""


def run(app, modules, work):
    exe = app / "Contents/MacOS/SpeakSlow"
    snap, origin, dest = work / "legacy.snapshot", work / "origin", work / "reviewed"
    env = dict(os.environ, NODE_PATH=str(modules))
    def legacy(path, mode):
        subprocess.run(["node", "--disable-warning=ExperimentalWarning", "-e", V2, ROOT, path, mode],
                       cwd=work, env=env, check=True, capture_output=True)
    legacy(snap, "seed")
    before = sha256(snap.read_bytes()).digest()
    # The launching profile has no user settings and owns no global shortcuts.
    origin.mkdir()
    with sqlite3.connect(origin/"candidate.sqlite3") as db:
        db.execute("CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)")
        db.execute("INSERT INTO settings(key,value) VALUES(?,?)",
                   ("hotkey_enabled", '{"typeless-recording":false,"copy-last":false}'))
    driver = life.build_quit_driver(work)
    first = retention.session.launch(app, origin, [])
    child = None
    def setting(key):
        return json.loads(life.query(dest, "SELECT value FROM settings WHERE key=?", (key,))[0][0])
    try:
        ui = retention.Controls(first)
        ui.open("資料匯入", "SpeakSlow 3 · 資料匯入")
        ui.field("歷史快照", snap)
        ui.field("目的資料夾", dest)
        ui.click("匯入複本")
        ui.shows("資料匯入狀態", "匯入完成")
        ui.click("開啟目的資料夾的候選")
        child = life.Instance.started_by_app(app, dest)
        ui = retention.Controls(child)
        def review():
            ui.open("寫作設定", "SpeakSlow 3 · 寫作設定")
            tree=ui.tree("審核改詞")
            tab=re.search(r"(?m)^\s*(\d+) (?:radio button|tab|button) [^\n]*審核改詞", tree)
            if not tab:
                raise RuntimeError("missing correction review tab")
            life.orca_ui("click","--app",ui.app,*ui.window,"--element-index",tab.group(1),"--no-screenshot")
        def select(original):
            row = life.wait(lambda: re.search(r"(?m)^\s*(\d+) table row [^\n]*" + re.escape(original),
                                              ui.tree(original)), "visible synthetic correction")
            life.orca_ui("click", "--app", ui.app, *ui.window, "--element-index", row.group(1), "--no-screenshot")
        def do(original, action, expected, globally=False):
            select(original)
            if globally:
                ui.click("套用至所有 App", "checkbox")
            ui.click(action)
            ui.shows("改詞審核狀態", expected)
        review()
        do("舊版全域", "撤回核准", "已撤回核准")
        do("舊版專用", "撤回核准", "已撤回核准")
        do("同名規則", "核准", "已有相同原詞", globally=True)
        assert life.query(dest, "SELECT original,replacement FROM dictionary") == [("同名規則","原有規則")]
        with sqlite3.connect(dest/"candidate.sqlite3") as db:
            db.execute("CREATE TRIGGER reject_queue BEFORE UPDATE ON settings WHEN OLD.key='correction_learning_v1' BEGIN SELECT RAISE(ABORT,'fixture');END")
        do("批次", "核准", "無法完成改詞審核")
        assert setting("scoped_dictionary_rules_v1")["rules"] == [] and setting("correction_undo_v1")["records"] == []
        with sqlite3.connect(dest/"candidate.sqlite3") as db:
            db.execute("DROP TRIGGER reject_queue")
        select("即時變更")
        with sqlite3.connect(dest/"candidate.sqlite3") as db:
            key="correction_learning_v1"
            queue=json.loads(db.execute("SELECT value FROM settings WHERE key=?", (key,)).fetchone()[0])
            next(c for c in queue["candidates"] if c["original"]=="即時變更")["replacement"]="目前用字"
            db.execute("UPDATE settings SET value=? WHERE key=?", (json.dumps(queue,ensure_ascii=False),key))
        ui.click("核准")
        ui.shows("改詞審核狀態", "候選已變更或過期")
        assert setting("scoped_dictionary_rules_v1")["rules"] == []
        do("批次", "核准", "已加入此 App")
        do("測試", "核准", "已加入全域字典", globally=True)
        do("忽略用詞", "忽略", "已忽略候選")
        assert len(setting("correction_undo_v1")["records"]) == 2
        # v2 opens an explicit copy of the Go-written database, then uses its
        # own apply/undo operations. The running candidate never shares it.
        back = work/"v2-readback.sqlite"
        with sqlite3.connect(dest/"candidate.sqlite3") as db:
            db.execute("VACUUM INTO ?", (str(back),))
            db.execute("UPDATE dictionary SET category='fixture-edit' WHERE original='測試'")
        legacy(back, "undo")
        do("測試", "撤回核准", "已保留目前字典")
        assert life.query(dest, "SELECT category FROM dictionary WHERE original='測試'")==[("fixture-edit",)]
        child.terminate(driver)
        child = None
        first.terminate(driver)
    finally:
        if child is not None: child.cleanup()
        first.cleanup()

    wav = work/"synthetic.wav"
    subprocess.run(["say","-v","Meijia (中文（台灣）)","-o",wav,"--data-format=LEI16@16000"],
                   input="今天要做語音測試，這是一個測試。".encode(),check=True)
    reopened = retention.session.launch(app, dest, [wav])
    try:
        rows = life.wait(lambda: life.query(dest,"SELECT raw_text,text FROM transcriptions"),
                         "real synthetic file committed")
        assert len(rows)==1 and rows[0][0] and "詞條驗收" in rows[0][1]
        assert life.query(dest, "SELECT count(*) FROM recording_commits")==[(1,)]
        assert len(setting("correction_undo_v1")["records"])==2
        reopened.terminate(driver)
    finally:
        reopened.cleanup()
    assert sha256(snap.read_bytes()).digest() == before
    states={c["original"]:c["state"] for c in setting("correction_learning_v1")["candidates"]}
    assert states["忽略用詞"]=="dismissed" and states["即時變更"]=="pending"
    return dict(binary_sha256=sha256(exe.read_bytes()).hexdigest(), snapshot_unchanged=True,
                imported_v2_approvals_undone=2, write_failure_atomic=True, duplicate_global_refused=True,
                manual_edit_preserved=True, ignored_candidate_persisted=True, stale_selection_rejected=True,
                go_approvals_undone_by_v2_on_copy=2, correct_application_scope=True,
                reopened_file_used_global_rule=True, history_rows=1, receipts=1)


if __name__ == "__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app",type=Path,required=True)
    parser.add_argument("--legacy-node-modules",type=Path,required=True)
    args=parser.parse_args()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="learning-",dir=ROOT/"out/v3-build") as d:
        print(json.dumps(run(args.app.resolve(),args.legacy_node_modules.resolve(),Path(d)),indent=2))
