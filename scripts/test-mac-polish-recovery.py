"""Observe incomplete provider replies, retry and normal Quit using only isolated synthetic dictation."""
import argparse
from hashlib import sha256
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import importlib.util
import json
from pathlib import Path
import queue
import sqlite3
import subprocess
import tempfile
import threading
import time

ROOT=Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location("retention",ROOT/"scripts/test-mac-audio-retention.py")
retention=importlib.util.module_from_spec(spec)
spec.loader.exec_module(retention)
life=retention.life


def run(app, work, previous):
    cases=queue.Queue()
    received=queue.Queue()
    partial="合成的半段回覆"
    complete="這是確認後的合成定稿。"
    class Handler(BaseHTTPRequestHandler):
        def log_message(self,*args):pass
        def do_POST(self):
            req=json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            mode=cases.get(timeout=5)
            message=req["messages"][-1]["content"]
            assert message.startswith("<transcript>\n") and message.endswith("\n</transcript>")
            baseline=message[len("<transcript>\n"):-len("\n</transcript>")]
            disconnected=threading.Event()
            received.put((mode,baseline,disconnected))
            if mode in ("pending","timeout"):
                if mode=="timeout":
                    self.send_response(200);self.send_header("Content-Type","application/json")
                    self.send_header("Content-Length","4096");self.end_headers()
                    self.wfile.write(b'{"choices":[');self.wfile.flush()
                self.connection.settimeout(80 if mode=="timeout" else 20)
                if self.connection.recv(1)==b"":disconnected.set()
                return
            body={"role":"assistant","content":complete if mode=="ok" else partial}
            reason={"ok":"stop","filtered":"content_filter","tools":"tool_calls"}[mode]
            if mode=="tools":body["tool_calls"]=[{"id":"synthetic-action"}]
            data=json.dumps({"choices":[{"message":body,"finish_reason":reason}]}).encode()
            self.send_response(200);self.send_header("Content-Type","application/json")
            self.send_header("Content-Length",str(len(data)));self.end_headers();self.wfile.write(data)
    server=ThreadingHTTPServer(("127.0.0.1",0),Handler)
    threading.Thread(target=server.serve_forever,daemon=True).start()
    def profile(name,save=False):
        p=work/name;p.mkdir()
        with sqlite3.connect(p/"candidate.sqlite3") as db:
            db.execute("CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)")
            settings={"enable_ai_optimization":True,"ai_provider":"custom","ai_model":"fixture","ai_api_key":"fixture",
                      "ai_base_url":f"http://127.0.0.1:{server.server_port}/v1","save_audio":save,
                      "hotkey_enabled":{"typeless-recording":False,"copy-last":False}}
            db.executemany("INSERT INTO settings(key,value) VALUES(?,?)",[(k,json.dumps(v)) for k,v in settings.items()])
            # File recognition and manual polish use distinct baselines: the former
            # applies the dictionary first; the latter starts from the exact ASR original.
            db.execute("CREATE TABLE dictionary(id INTEGER PRIMARY KEY AUTOINCREMENT,original TEXT NOT NULL,replacement TEXT NOT NULL,category TEXT DEFAULT '',enabled INTEGER DEFAULT 1,created_at DATETIME DEFAULT CURRENT_TIMESTAMP)")
            db.execute("INSERT INTO dictionary(original,replacement) VALUES('測試','合成驗收')")
        return p
    driver=life.build_quit_driver(work)
    wav=work/"synthetic.wav"
    subprocess.run(["say","-v","Meijia (中文（台灣）)","-o",wav,"--data-format=LEI16@16000"],
                   input="今天要做語音測試，這是一個測試。".encode(),check=True)
    sql="SELECT id,raw_text,text,processed_text,audio_path,duration,file_size FROM transcriptions ORDER BY id"
    receipt="SELECT job_id,transcription_id FROM recording_commits"
    result={"binary_sha256":sha256((app/"Contents/MacOS/SpeakSlow").read_bytes()).hexdigest()}
    try:
        target=profile("partial")
        cases.put("filtered")
        live=retention.session.launch(app,target,[wav])
        try:
            _,baseline,_=received.get(timeout=20)
            rows=life.wait(lambda:life.query(target,sql),"automatic history commit")
            receipts=life.query(target,receipt)
            assert len(rows)==len(receipts)==1 and rows[0][1] and "合成驗收" in baseline
            original=rows[0]
            result.update(automatic_partial_became_final=original[2]==partial,
                          automatic_kept_dictation_baseline=original[2]==baseline)
            if not previous:
                assert original[2]==baseline and original[4] is None and not list((target/"audio").glob("*.wav"))
                life.wait(lambda:life.ui_status(live.pid,"潤稿未完成"),"partial response reported")
                ui=retention.Controls(live);ui.open("查看歷史","SpeakSlow 3 · 歷史")
                cases.put("tools");ui.click("重新潤稿（自訂服務）")
                _,manual,_=received.get(timeout=15)
                assert manual==original[1].strip()
                ui.shows("歷史狀態","回覆未完成")
                assert life.query(target,sql)==rows and life.query(target,receipt)==receipts
                cases.put("ok");ui.click("重新潤稿（自訂服務）")
                _,manual,_=received.get(timeout=15)
                assert manual==original[1].strip()
                ui.shows("潤稿候選文字",complete)
                assert life.query(target,sql)==rows
                ui.click("套用此定稿");ui.shows("歷史文字",complete)
                updated=life.query(target,sql)
                assert updated==[(*original[:2],complete,*original[3:])] and life.query(target,receipt)==receipts
                result.update(retry_failed_preview_preserved=True,retry_applied_same_row=True,receipts_after_retry=1)
            live.terminate(driver)
        finally:live.cleanup()
        if not previous:
            target=profile("timeout")
            cases.put("timeout")
            live=retention.session.launch(app,target,[wav])
            try:
                _,baseline,ended=received.get(timeout=20)
                start=time.monotonic()
                assert not life.query(target,sql)
                life.wait(lambda:life.ui_status(live.pid,"潤稿逾時"),"real body-read timeout",75)
                elapsed=time.monotonic()-start
                rows=life.query(target,sql)
                assert len(rows)==len(life.query(target,receipt))==1 and rows[0][2]==baseline
                assert rows[0][1] and rows[0][1]!=baseline and ended.wait(5)
                result.update(provider_timeout_preserved_baseline=True,timeout_observed_seconds=round(elapsed,2))
                live.terminate(driver)
            finally:live.cleanup()
        outcomes={}
        modes=[("quit_keep",True),("quit_drop",False),("cancel",False)]
        if not previous:modes.extend([("crash",False),("write_error",False)])
        for label,save in modes:
            target=profile(label,save)
            cases.put("pending")
            live=retention.session.launch(app,target,[wav])
            try:
                _,baseline,ended=received.get(timeout=20)
                assert life.query(target,sql)==[] and life.query(target,receipt)==[]
                if label=="cancel":
                    ui=retention.Controls(live)
                    ui.click("取消目前工作");life.wait(lambda:life.ui_status(live.pid,"已取消"),"cancel status")
                if label=="write_error":
                    with sqlite3.connect(target/"candidate.sqlite3") as db:
                        db.execute("CREATE TRIGGER reject_quit_commit BEFORE INSERT ON recording_commits BEGIN SELECT RAISE(ABORT,'fixture');END")
                    assert live.active()
                    subprocess.run([driver,str(live.pid),live.exe],check=True)
                    life.wait(lambda:life.ui_status(live.pid,"結束中止"),"DB write failure vetoed normal quit")
                    assert live.active() and not life.query(target,sql) and not life.query(target,receipt)
                    with sqlite3.connect(target/"candidate.sqlite3") as db:db.execute("DROP TRIGGER reject_quit_commit")
                live.terminate(driver,abrupt=label=="crash")
                assert ended.wait(5)
            finally:live.cleanup()
            immediate=life.query(target,sql)
            for _ in range(2):
                new=retention.session.launch(app,target,[])
                try:new.terminate(driver)
                finally:new.cleanup()
            rows=life.query(target,sql)
            receipts=life.query(target,receipt)
            kept_wavs=list((target/"audio").glob("*.wav"))
            outcomes[label]=dict(rows_at_exit=len(immediate),rows_after_two_restarts=len(rows),
                                 raw_and_baseline_preserved=bool(rows and rows[0][1] and rows[0][2]==baseline),
                                 receipts=len(receipts),retained_wavs=len(kept_wavs))
            if label=="cancel":
                assert not immediate and not rows and not receipts and not kept_wavs
            elif label in ("crash","write_error"):
                assert not immediate and len(rows)==len(receipts)==len(kept_wavs)==1
                assert not rows[0][1] and rows[0][4] and kept_wavs[0]==Path(rows[0][4])
                new=retention.session.launch(app,target,[])
                try:
                    ui=retention.Controls(new);ui.open("查看歷史","SpeakSlow 3 · 歷史")
                    ui.click("重新辨識")
                    life.wait(lambda:life.ui_status(new.pid,"已更新原歷史紀錄"),"recovered audio re-recognized",30)
                    updated=life.query(target,sql)
                    assert len(updated)==1 and updated[0][1] and updated[0][2]==baseline
                    assert updated[0][0]==rows[0][0] and life.query(target,receipt)==receipts
                    outcomes[label]["audio_retry_updated_same_row"]=True
                    new.terminate(driver)
                finally:new.cleanup()
            elif not previous:
                assert len(immediate)==1 and rows==immediate and len(receipts)==1 and receipts[0][1]==rows[0][0]
                assert rows[0][1] and rows[0][2]==baseline and bool(rows[0][4])==save and len(kept_wavs)==int(save)
                if save:assert kept_wavs==[Path(rows[0][4])] and kept_wavs[0].stat().st_size==rows[0][6]
        result["interruption"]=outcomes
        assert cases.empty() and received.empty()
        return result
    finally:
        server.shutdown();server.server_close()


if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app",type=Path,required=True)
    parser.add_argument("--observe-previous",action="store_true")
    args=parser.parse_args()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="polish-recovery-",dir=ROOT/"out/v3-build") as tmp:
        print(json.dumps(run(args.app.resolve(),Path(tmp),args.observe_previous),indent=2))
