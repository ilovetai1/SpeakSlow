"""Verify manual model previews and explicit confirmation in the packaged history window."""
import argparse
from hashlib import sha256
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import importlib.util
import json
from pathlib import Path
import queue
import re
import sqlite3
import subprocess
import tempfile
import threading

ROOT=Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location("session", ROOT/"scripts/test-mac-session-result.py")
session=importlib.util.module_from_spec(spec)
spec.loader.exec_module(session)
life=session.life
RAW, CURRENT, CANDIDATE, OTHER="歷史原文測試","既有定稿測試","潤稿候選測試","另一筆舊定稿"

def run(app, work):
    cases=queue.Queue()
    seen=[]
    class Handler(BaseHTTPRequestHandler):
        def log_message(self,*args): pass
        def do_POST(self):
            req=json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            messages=req.get("messages",[])
            seen.append(self.path=="/v1/chat/completions" and len(messages)==2
                        and messages[0].get("content")=="fixture instruction"
                        and messages[1].get("content")=="<transcript>\n"+RAW+"\n</transcript>")
            mode,started,release,disconnected=cases.get(timeout=4)
            started.set()
            if mode=="wait":
                release.wait(12)
            if mode=="cancel":
                self.connection.settimeout(12)
                if self.connection.recv(1)==b"":disconnected.set()
                return
            if mode=="error":
                self.send_error(503)
                return
            data=json.dumps({"choices":[{"message":{"role":"assistant","content":"整理結果：\n```text\n"+CANDIDATE+"\n```"},"finish_reason":"stop"}]}).encode()
            self.send_response(200)
            self.send_header("Content-Type","application/json")
            self.send_header("Content-Length",str(len(data)))
            self.end_headers()
            self.wfile.write(data)
    server=ThreadingHTTPServer(("127.0.0.1",0),Handler)
    threading.Thread(target=server.serve_forever,daemon=True).start()
    try:
        driver=life.build_quit_driver(work)
        seed=work/"seed"
        live=session.launch(app,seed,[])
        try:live.terminate(driver)
        finally:live.cleanup()
        snapshot=work/"v2.snapshot"
        settings={"enable_ai_optimization":False,"ai_provider":"custom","ai_model":"fixture","ai_api_key":"fixture",
                  "ai_base_url":f"http://127.0.0.1:{server.server_port}/v1","transcript_polishing_prompt":"fixture instruction",
                  "writing_profile":"auto","writing_profile_apps":{"org.fixture.private":"email"},
                  "context_aware_polishing_enabled":True, "hotkey_enabled":{"typeless-recording":False,"copy-last":False}}
        with sqlite3.connect(seed/"candidate.sqlite3") as db:
            db.executemany("INSERT OR REPLACE INTO settings(key,value) VALUES(?,?)",[(k,json.dumps(v)) for k,v in settings.items()])
            db.executemany("INSERT INTO transcriptions(id,text,raw_text,processed_text) VALUES(?,?,?,?)",
                           [(1,OTHER,None,None),(2,CURRENT,RAW,"舊欄位")])
            db.execute("INSERT INTO recording_commits VALUES('fixture',2)")
            db.commit()
            db.execute("VACUUM INTO ?",(str(snapshot),))
        digest=sha256(snapshot.read_bytes()).digest()
        profile=work/"candidate"
        subprocess.run([app/"Contents/MacOS/SpeakSlow","-profile",profile,"-import-copy",snapshot],check=True,capture_output=True)
        live=session.launch(app,profile,[])
        window=[]
        pid=f"pid:{live.pid}"
        def tree(label):
            return life.orca_ui("get-app-state","--app",pid,*window,"--query",label,"--no-screenshot")["snapshot"]["treeText"]
        def click(label,kind="button"):
            def find():
                return re.search(r"(?m)^\s*(\d+) "+kind+r" "+re.escape(label),tree(label))
            index=life.wait(find,"history control "+label).group(1)
            life.orca_ui("click","--app",pid,*window,"--element-index",index,"--no-screenshot")
        def shows(label,value):
            life.wait(lambda:value in tree(label),"history readback "+label)
        def open_window():
            nonlocal window
            window=[]
            click("查看歷史")
            w=life.orca_ui("wait","--app",pid,"--window-title","SpeakSlow 3 · 歷史","--timeout","12000")["windows"][0]
            window=["--window-id",str(w["id"])]
        def close_window():
            index=re.search(r"(?m)^\s*(\d+) close button",tree("close button")).group(1)
            life.orca_ui("click","--app",pid,*window,"--element-index",index,"--no-screenshot")
        def start(mode):
            started,release,disconnected=(threading.Event() for _ in range(3))
            cases.put((mode,started,release,disconnected))
            click("重新潤稿（自訂服務）")
            assert started.wait(5)
            return release,disconnected
        def row():
            return life.query(profile,"SELECT raw_text,text,processed_text,audio_path FROM transcriptions WHERE id=2")[0]
        try:
            open_window()
            shows("歷史文字",CURRENT)
            start("ok")
            shows("潤稿候選文字",CANDIDATE)
            shows("歷史文字",CURRENT)
            assert row()==(RAW,CURRENT,"舊欄位",None)
            click("取消潤稿")
            shows("歷史狀態","已取消潤稿")
            assert row()[1]==CURRENT
            start("ok")
            shows("潤稿候選文字",CANDIDATE)
            click("套用此定稿")
            shows("歷史文字",CANDIDATE)
            assert row()==(RAW,CANDIDATE,None,None)
            start("error")
            shows("歷史狀態","無法產生預覽")
            assert row()[1]==CANDIDATE
            release,_=start("wait")
            with sqlite3.connect(profile/"candidate.sqlite3") as db:
                db.execute("UPDATE transcriptions SET text='新的定稿' WHERE id=2")
            release.set()
            shows("歷史狀態","歷史已變更")
            shows("歷史文字","新的定稿")
            start("ok")
            shows("潤稿候選文字",CANDIDATE)
            with sqlite3.connect(profile/"candidate.sqlite3") as db:
                db.execute("UPDATE transcriptions SET text='並行變更' WHERE id=2")
            click("套用此定稿")
            shows("歷史狀態","歷史已變更")
            shows("歷史文字","並行變更")
            start("ok")
            shows("潤稿候選文字",CANDIDATE)
            with sqlite3.connect(profile/"candidate.sqlite3") as db:
                db.execute("CREATE TRIGGER reject_apply BEFORE UPDATE ON transcriptions BEGIN SELECT RAISE(ABORT,'fixture'); END")
            click("套用此定稿")
            shows("歷史狀態","定稿儲存失敗")
            assert row()[1]=="並行變更"
            with sqlite3.connect(profile/"candidate.sqlite3") as db:
                db.execute("DROP TRIGGER reject_apply")
            _,selection_disconnected=start("cancel")
            def pick_row(value):
                def find_row():
                    return re.search(r"(?m)^\s*(\d+) table row [^\n]*"+re.escape(value),tree(value))
                index=life.wait(find_row,"matching synthetic row").group(1)
                life.orca_ui("click","--app",pid,*window,"--element-index",index,"--no-screenshot")
            pick_row(OTHER)
            assert selection_disconnected.wait(5)
            shows("歷史文字",OTHER)
            pick_row("並行變更")
            _,disconnected=start("cancel")
            close_window()
            assert disconnected.wait(5)
            open_window()
            shows("歷史文字","並行變更")
            assert row()==(RAW,"並行變更",None,None)
            assert life.query(profile,"SELECT count(*) FROM transcriptions")==[(2,)]
            assert life.query(profile,"SELECT job_id,transcription_id FROM recording_commits")==[("fixture",2)]
            _,quit_disconnected=start("cancel")
            live.terminate(driver)
            assert quit_disconnected.wait(5)
        finally:live.cleanup()
        assert len(seen)==9 and all(seen) and sha256(snapshot.read_bytes()).digest()==digest
        return dict(manual_preview_with_auto_polishing_off=True, baseline_and_prompt_verified=True, no_audio_required=True,
                    preview_left_history_untouched=True, cancel_kept_final=True, explicit_apply_updated_selected_row=True,
                    provider_failure_kept_final=True, changed_during_generation_rejected=True, changed_before_confirm_rejected=True,
                    failed_confirm_kept_final=True, selection_cancelled_request=True, closing_window_cancelled_http_request=True, normal_quit_cancelled_request=True, raw_preserved=True, history_rows=2, original_receipts=1,
                    final_receipts=1, source_snapshot_unchanged=True, loopback_requests=len(seen))
    finally:
        server.shutdown()
        server.server_close()

if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app",type=Path,required=True)
    args=parser.parse_args()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="history-polish-",dir=ROOT/"out/v3-build") as work:
        print(json.dumps(run(args.app.resolve(),Path(work)),indent=2))
