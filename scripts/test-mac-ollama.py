"""Use the real installed Ollama and a pre-provisioned public test model with disposable Mac profiles."""
import argparse
from hashlib import sha256
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import importlib.util
import json
import os
from pathlib import Path
import re
import signal
import socket
import threading
import sqlite3
import subprocess
import tempfile
import time
import urllib.request

ROOT=Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location("retention",ROOT/"scripts/test-mac-audio-retention.py")
retention=importlib.util.module_from_spec(spec)
spec.loader.exec_module(retention)
life=retention.life
MODEL="smollm2:135m-instruct-q4_K_M"
HASH="fd316850965252d917ac2bf811adef10ba91e129e5f2809f2a24a8501ff73e4f"
PORT=11434


def api(path):
    with urllib.request.build_opener(urllib.request.ProxyHandler({})).open(f"http://127.0.0.1:{PORT}"+path,timeout=2) as r:
        return json.load(r)


def free_port():
    with socket.socket() as s:
        return s.connect_ex(("127.0.0.1",PORT))!=0


def require_free():
    if not free_port():
        raise RuntimeError("standard Ollama port already occupied; isolated runtime test requires a free port")


def listener(pid):
    return subprocess.run(["/usr/sbin/lsof","-nP","-a","-p",str(pid),f"-iTCP:{PORT}","-sTCP:LISTEN"],
                          stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,timeout=5).returncode==0


def owned(live,exe):
    ps=life.processes()
    guard=next((p for p,i in ps.items() if i==(live.pid,str(live.exe))),None)
    if guard is None:return None
    daemon=next((p for p,(parent,cmd) in ps.items() if parent==guard and Path(cmd).resolve()==exe.resolve()),None)
    if daemon is None or not listener(daemon):return None
    return guard,daemon


def launch(app,profile,models,files=()):
    subprocess.run(["open","-g","-n","--env",f"OLLAMA_MODELS={models}","-a",app,*files,
                    "--args","-profile",profile],check=True)
    live=life.Instance.started_by_app(app,profile)
    try:
        life.orca_ui("wait","--app",f"pid:{live.pid}","--window-title","SpeakSlow 3 · 語音輸入","--timeout","15000")
        return live
    except Exception:
        live.cleanup();raise


def open_models(live):
    ui=retention.Controls(live)
    ui.open("寫作設定","SpeakSlow 3 · 寫作設定")
    tab=re.search(r"(?m)^\s*(\d+) (?:radio button|tab|button) [^\n]*本機模型",ui.tree("本機模型"))
    assert tab
    life.orca_ui("click","--app",ui.app,*ui.window,"--element-index",tab.group(1),"--no-screenshot")
    return ui


def row_click(ui,name):
    index=life.wait(lambda:re.search(r"(?m)^\s*(\d+) table row [^\n]*"+re.escape(name),ui.tree(name)),
                    "verified public local model listed").group(1)
    life.orca_ui("click","--app",ui.app,*ui.window,"--element-index",index,"--no-screenshot")


def profile_at(work,name):
    profile=work/name;profile.mkdir()
    with sqlite3.connect(profile/"candidate.sqlite3") as c:
        c.execute("CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)")
        c.executemany("INSERT INTO settings(key,value) VALUES(?,?)",[(k,json.dumps(v)) for k,v in {
            "hotkey_enabled":{"typeless-recording":False,"copy-last":False},"save_audio":False,
            "enable_ai_optimization":False,"ai_provider":"apple_on_device",
            "transcript_polishing_prompt":"Write one short sentence in English."}.items()])
    return profile


def setting(profile,key):
    rows=life.query(profile,"SELECT value FROM settings WHERE key=?",(key,))
    return json.loads(rows[0][0]) if rows else None


def quit_and_check(live,driver,pids,abrupt=False):
    live.terminate(driver,abrupt=abrupt)
    life.wait(lambda:all(p not in life.processes() for p in pids) and free_port(),"owned processes and listener exited",20)


def disable_during_chat(app, models, work, voice, driver, expected_baseline):
    """Hold a real app request open on loopback until the user disables polishing."""
    entered, disconnected = threading.Event(), threading.Event()
    counts = {"chat": 0, "unload": 0}

    class PendingChat(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def reply(self, data):
            body = json.dumps(data).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self):
            if self.path == "/api/tags":
                self.reply({"models": [{"name": MODEL, "digest": HASH}]})
            else:
                self.send_error(404)

        def do_POST(self):
            payload = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            if self.path == "/api/show":
                self.reply({"capabilities": ["completion"]})
            elif self.path == "/api/chat" and payload.get("model") == MODEL:
                counts["chat"] += 1
                entered.set()
                self.connection.settimeout(30)
                if not self.rfile.read(1):
                    disconnected.set()
            elif self.path == "/api/generate" and payload.get("model") == MODEL and payload.get("keep_alive") == 0:
                counts["unload"] += 1
                self.reply({"done": True, "done_reason": "unload"})
            else:
                self.send_error(404)

    profile = profile_at(work, "disable-in-flight")
    with sqlite3.connect(profile / "candidate.sqlite3") as db:
        for k, v in {"enable_ai_optimization": True, "ai_provider": "ollama", "ai_model": MODEL}.items():
            db.execute("INSERT OR REPLACE INTO settings(key,value) VALUES(?,?)", (k, json.dumps(v)))
    with ThreadingHTTPServer(("127.0.0.1", PORT), PendingChat) as server:
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            live = launch(app, profile, models, [voice])
            try:
                assert entered.wait(20)
                ui = open_models(live)
                ui.click("停用並釋放")
                ui.shows("本機模型狀態", "已釋放本機潤稿資源")
                assert disconnected.wait(3) and setting(profile, "enable_ai_optimization") is False
                life.wait(lambda: life.query(profile, "SELECT count(*) FROM recording_commits") == [(1,)],
                          "interrupted polishing committed baseline once")
                assert life.query(profile, "SELECT raw_text,text,audio_path FROM transcriptions") == [(*expected_baseline, None)]
                live.terminate(driver)
            finally:
                live.cleanup()
        finally:
            server.shutdown()
            thread.join()
    assert counts == {"chat": 1, "unload": 1}
    return counts


def run(app,models,work):
    manifest=models/"manifests/registry.ollama.ai/library/smollm2"/MODEL.split(":")[1]
    assert models.is_relative_to(ROOT/"out/v3-build") and sha256(manifest.read_bytes()).hexdigest()==HASH
    exe=next(p for p in [Path("/opt/homebrew/bin/ollama"),Path("/usr/local/bin/ollama"),
                         Path("/Applications/Ollama.app/Contents/Resources/ollama")] if p.is_file())
    require_free()
    driver=life.build_quit_driver(work)
    voice=work/"voice.wav"
    subprocess.run(["say","-v","Samantha","-o",voice,"--data-format=LEI16@16000"],
                   input=b"Hello, world.",check=True)
    profile=profile_at(work,"owned")
    live=launch(app,profile,models)
    try:
        ui=open_models(live)
        assert free_port() and setting(profile,"enable_ai_optimization") is False
        ui.click("重新整理模型");ui.shows("本機模型狀態","已重新整理本機模型")
        first=life.wait(lambda:owned(live,exe),"candidate-owned Ollama listener")
        assert any(m["name"]==MODEL and m["digest"]==HASH for m in api("/api/tags")["models"])
        assert not api("/api/ps")["models"]
        row_click(ui,MODEL);ui.click("啟用自動潤稿");ui.shows("本機模型狀態","已啟用本機自動潤稿")
        assert setting(profile,"ai_provider")=="ollama" and setting(profile,"ai_model")==MODEL
        quit_and_check(live,driver,first)
    finally:live.cleanup()
    live=launch(app,profile,models,[voice])
    try:
        life.wait(lambda:life.ui_status(live.pid,"音檔已存入歷史"),"real local generation committed",85)
        rows=life.query(profile,"SELECT raw_text,text,audio_path FROM transcriptions")
        assert len(rows)==1 and rows[0][0] and rows[0][1] and rows[0][1]!=rows[0][0] and rows[0][2] is None
        assert life.query(profile,"SELECT count(*) FROM recording_commits")==[(1,)]
        guard,daemon=life.wait(lambda:owned(live,exe),"owned inference listener")
        loaded=api("/api/ps")["models"]
        assert any(m["name"]==MODEL and m["digest"]==HASH for m in loaded)
        ui=open_models(live);ui.click("停用並釋放");ui.shows("本機模型狀態","已釋放本機潤稿資源")
        assert setting(profile,"enable_ai_optimization") is False
        life.wait(lambda:guard not in life.processes() and daemon not in life.processes() and free_port(),"explicit disable drained owned server")
        ui.click("重新整理模型");ui.shows("本機模型狀態","已重新整理本機模型")
        owned_pair=life.wait(lambda:owned(live,exe),"new owned server after release")
        row_click(ui,MODEL);ui.click("啟用自動潤稿");ui.shows("本機模型狀態","已啟用本機自動潤稿")
        quit_and_check(live,driver,owned_pair)
    finally:live.cleanup()
    live=launch(app,profile,models,[voice])
    try:
        life.wait(lambda:life.ui_status(live.pid,"音檔已存入歷史"),"second owned generation committed",85)
        assert life.query(profile,"SELECT count(*) FROM recording_commits")==[(2,)]
        owned_pair=life.wait(lambda:owned(live,exe),"owned server with loaded model")
        assert any(m["digest"]==HASH for m in api("/api/ps")["models"])
        runners=[pid for pid,(parent,cmd) in life.processes().items() if parent==owned_pair[1]]
        assert runners, "loaded model has no observed runner process"
        quit_and_check(live,driver,(*owned_pair,*runners),abrupt=True)
    finally:live.cleanup()
    # Separate, genuine external service under a Popen handle. Never reuse or
    # stop a preexisting system listener during acceptance.
    require_free()
    env=dict(os.environ,OLLAMA_MODELS=str(models),OLLAMA_HOST=f"127.0.0.1:{PORT}",
             OLLAMA_NO_CLOUD="1",OLLAMA_NOPRUNE="1",OLLAMA_DEBUG="0")
    external=subprocess.Popen([exe,"serve"],env=env,stdin=subprocess.DEVNULL,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
    try:
        life.wait(lambda:external.poll() is None and listener(external.pid),"test-owned external listener",15)
        live=launch(app,profile,models,[voice])
        try:
            life.wait(lambda:life.ui_status(live.pid,"音檔已存入歷史"),"external generation before quit",85)
            assert any(m["digest"]==HASH for m in api("/api/ps")["models"])
            assert not owned(live,exe)
            live.terminate(driver)
        finally:live.cleanup()
        assert external.poll() is None and listener(external.pid)
        assert any(m["digest"]==HASH for m in api("/api/ps")["models"])
        live=launch(app,profile,models,[voice])
        try:
            life.wait(lambda:life.ui_status(live.pid,"音檔已存入歷史"),"external local generation committed",85)
            assert not owned(live,exe) and any(m["name"]==MODEL for m in api("/api/ps")["models"])
            ui=open_models(live);ui.click("停用並釋放");ui.shows("本機模型狀態","已釋放本機潤稿資源")
            life.wait(lambda:not any(m["name"]==MODEL for m in api("/api/ps")["models"]),"used model unloaded by daemon",15)
            live.terminate(driver)
            assert listener(external.pid)
        finally:live.cleanup()
        assert life.query(profile,"SELECT count(*) FROM recording_commits")==[(4,)]
        assert life.query(profile,"SELECT count(*) FROM transcriptions WHERE length(raw_text)>0 AND length(text)>0")==[(4,)]
        version=api("/api/version")["version"]
    finally:
        if external.poll() is None:
            external.terminate()
            try:external.wait(timeout=10)
            except subprocess.TimeoutExpired:external.kill();external.wait()
    life.wait(free_port,"isolated external service ended")
    # An imported missing model stays selected and must not be replaced/downloaded.
    empty=work/"empty-models";empty.mkdir()
    missing=profile_at(work,"missing")
    with sqlite3.connect(missing/"candidate.sqlite3") as c:
        for k,v in {"enable_ai_optimization":True,"ai_provider":"ollama","ai_model":MODEL}.items():
            c.execute("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value",(k,json.dumps(v)))
    live=launch(app,missing,empty,[voice])
    try:
        life.wait(lambda:life.ui_status(live.pid,"本機模型不可用"),"missing model shown",25)
        rows=life.query(missing,"SELECT raw_text,text FROM transcriptions")
        assert len(rows)==1 and all(rows[0]) and setting(missing,"ai_model")==MODEL
        assert not api("/api/tags")["models"] and not [p for p in empty.rglob("*") if p.is_file()]
        quit_and_check(live,driver,life.wait(lambda:owned(live,exe),"empty owned runtime"))
    finally:live.cleanup()
    interrupted=disable_during_chat(app,models,work,voice,driver,rows[0])
    return dict(binary_sha256=sha256((app/"Contents/MacOS/SpeakSlow").read_bytes()).hexdigest(),
                ollama_version=version,model=MODEL,manifest_sha256=HASH,
                no_start_on_open=True,refresh_started_owned=True,listing_did_not_load_model=True,
                actual_chat_owned=True,actual_chat_external=True,owned_quit_stopped=True,
                owned_disable_stopped=True,owned_host_kill_released_listener=True,external_quit_preserved_listener=True,
                external_disable_unloaded_used_model=True,missing_model_no_download=True,
                owned_host_kill_released_loaded_children=len(runners),external_quit_preserved_loaded_model=True,
                interrupted_chat_fixture=interrupted,interrupted_matches_file_baseline=True,interrupted_baseline_receipts=1,
                successful_file_rows=4,successful_file_receipts=4,quality_scored=False,
                microphone_exercised=False)

if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app",type=Path,required=True);parser.add_argument("--models",type=Path,required=True)
    args=parser.parse_args()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="ollama-e2e-",dir=ROOT/"out/v3-build") as tmp:
        print(json.dumps(run(args.app.resolve(),args.models.resolve(),Path(tmp)),indent=2))
