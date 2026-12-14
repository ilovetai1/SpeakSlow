"""Exercise the writing preferences and file transcription in the actual macOS candidate."""
import argparse
from hashlib import sha256
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import importlib.util
import json
from pathlib import Path
import re
import sqlite3
import subprocess
import tempfile
import threading

ROOT=Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location("session_result",ROOT/"scripts/test-mac-session-result.py")
session=importlib.util.module_from_spec(spec)
spec.loader.exec_module(session)
life=session.life
APP_ID="org.fixture.private"
SENTINEL="synthetic-private-vocabulary"
ORIGINAL="僅整理測試文字。"
REVISED="保留原意，修正測試文字標點。"
FINAL="合成驗收定稿。"

def run(app,work):
    received=[]
    class Handler(BaseHTTPRequestHandler):
        def log_message(self,*args): pass
        def do_POST(self):
            body=json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            received.append((self.path,body))
            reply=json.dumps({"choices":[{"message":{"role":"assistant","content":FINAL},"finish_reason":"stop"}]}).encode()
            self.send_response(200)
            self.send_header("Content-Type","application/json")
            self.send_header("Content-Length",str(len(reply)))
            self.end_headers()
            self.wfile.write(reply)
    server=ThreadingHTTPServer(("127.0.0.1",0),Handler)
    threading.Thread(target=server.serve_forever,daemon=True).start()
    try:
        driver=life.build_quit_driver(work)
        seed=work/"seed"
        live=session.launch(app,seed,[])
        try: live.terminate(driver)
        finally: live.cleanup()
        snapshot=work/"v2.snapshot"
        settings={"writing_profile":"note","writing_profile_apps":{APP_ID:"email"},
                  "transcript_polishing_prompt":ORIGINAL,"enable_ai_optimization":True,
                  "ai_provider":"custom","ai_model":"fixture","ai_api_key":"fixture",
                  "ai_base_url":f"http://127.0.0.1:{server.server_port}/v1",
                  "hotkey_enabled":{"typeless-recording":False,"copy-last":False},
                  "scoped_dictionary_rules_v1":{"version":1,"rules":[{"id":"fixture","revision":1,"original":"測試","replacement":SENTINEL,
                          "scope":{"kind":"app","bundleId":APP_ID},"enabled":True}]}}
        with sqlite3.connect(seed/"candidate.sqlite3") as db:
            db.executemany("INSERT OR REPLACE INTO settings(key,value) VALUES(?,?)",[(k,json.dumps(v)) for k,v in settings.items()])
            db.commit()
            db.execute("VACUUM INTO ?",(str(snapshot),))
        digest=sha256(snapshot.read_bytes()).digest()
        profile=work/"candidate"
        subprocess.run([app/"Contents/MacOS/SpeakSlow","-profile",profile,"-import-copy",snapshot],check=True,capture_output=True)
        live=session.launch(app,profile,[])
        try:
            pid=f"pid:{live.pid}"
            window=[]
            def tree(label):
                return life.orca_ui("get-app-state","--app",pid,*window,"--query",label,"--no-screenshot")["snapshot"]["treeText"]
            def index(label,kind):
                m=re.search(r"(?m)^\s*(\d+) "+kind+r"[^\n]*"+re.escape(label),tree(label))
                if not m: raise RuntimeError("missing control " + label)
                return m.group(1)
            def click(label):
                life.orca_ui("click","--app",pid,*window,"--element-index",index(label,"button"),"--no-screenshot")
            click("寫作設定")
            wins=life.orca_ui("wait","--app",pid,"--window-title","SpeakSlow 3 · 寫作設定","--timeout","10000")["windows"]
            window=["--window-id",str(wins[0]["id"])]
            assert "筆記" in tree("預設寫作格式") and ORIGINAL in tree("潤稿提示詞")
            def set_instruction(value):
                life.orca_ui("set-value","--app",pid,*window,"--element-index",index("潤稿提示詞","text entry area"),"--value",value,"--no-screenshot")
                click("儲存寫作設定")
            set_instruction(" ")
            assert "提示詞不可為空" in tree("不可為空") and json.loads(life.query(profile,"SELECT value FROM settings WHERE key='transcript_polishing_prompt'")[0][0])==ORIGINAL
            set_instruction("  "+REVISED+"  ")
            assert "寫作設定已儲存" in tree("已儲存")
            assert json.loads(life.query(profile,"SELECT value FROM settings WHERE key='transcript_polishing_prompt'")[0][0])==REVISED
            live.terminate(driver)
        finally: live.cleanup()
        wav=work/"synthetic.wav"
        subprocess.run(["say","-v","Eddy (中文（台灣）)","-o",wav,"--data-format=LEI16@16000","這是測試語音。"],check=True)
        live=session.launch(app,profile,[wav])
        try:
            life.wait(lambda:life.ui_status(live.pid,"音檔已存入歷史"),"file transcription and polishing")
            rows=life.query(profile,"SELECT text,length(raw_text)>0,raw_text<>text FROM transcriptions JOIN recording_commits ON id=transcription_id")
            assert rows==[(FINAL,1,1)] and FINAL in session.state(live.pid,"本次辨識文字")
            assert len(received)==1 and received[0][0]=="/v1/chat/completions"
            messages=received[0][1]["messages"]
            assert len(messages)==2 and messages[0]["role"]=="system" and messages[0]["content"].startswith(REVISED+"\n寫作格式：整理成易讀的筆記段落")
            assert messages[1]["role"]=="user" and messages[1]["content"].startswith("<transcript>\n")
            encoded=json.dumps(received[0][1],ensure_ascii=False)
            assert APP_ID not in encoded and SENTINEL not in encoded
            live.terminate(driver)
        finally: live.cleanup()
        assert sha256(snapshot.read_bytes()).digest()==digest
        return dict(snapshot_unchanged=True, imported_note_and_prompt_visible=True, empty_prompt_rejected=True,
                    saved_prompt_trimmed=True, launch_services_audio=True, loopback_requests=1,
                    only_resolved_style_and_transcript_sent=True, raw_and_polished_retained=True,
                    receipts=1, actual_microphone=False, external_service_contacted=False)
    finally:
        server.shutdown()
        server.server_close()

if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app",type=Path,required=True)
    args=parser.parse_args()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="writing-",dir=ROOT/"out/v3-build") as directory:
        print(json.dumps(run(args.app.resolve(),Path(directory)),indent=2))
