"""Compare repeated history-window cycles with and without playing a silent 30min WAV."""
from pathlib import Path
import argparse
import importlib.util
import json
import re
import subprocess
import tempfile
import time

ROOT=Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location("history_cases",ROOT/"scripts/test-mac-history.py")
history=importlib.util.module_from_spec(spec);spec.loader.exec_module(history)
life=history.life

def sample(pid):
    return {"at_ns":time.monotonic_ns(),**history.usage.usage(pid)}

def run(app,directory,snapshot,audio,driver,play):
    profile=directory/("play" if play else "control")
    subprocess.run([app/"Contents/MacOS/SpeakSlow","-profile",profile,"-import-copy",snapshot,"-import-audio",audio],check=True)
    app_instance=life.Instance(app,profile,[])
    target=f"pid:{app_instance.pid}";window=[]
    def tree(q):
        return life.orca_ui("get-app-state","--app",target,*window,"--query",q,"--no-screenshot")["snapshot"]["treeText"]
    def click(q,pattern):
        idx=life.wait(lambda:re.search(pattern,tree(q)),"history sampling control").group(1)
        life.orca_ui("click","--app",target,*window,"--element-index",idx,"--no-screenshot")
    rows=[]
    try:
        for _ in range(4):
            window=[];click("查看歷史",r"(?m)^\s*(\d+) button 查看歷史")
            window=["--window-id",str(life.orca_ui("wait","--app",target,"--window-title","SpeakSlow 3 · 歷史")["windows"][0]["id"])]
            click("長錄音驗收",r"(?m)^\s*(\d+) table row [^\n]*長錄音驗收")
            life.wait(lambda:"長錄音驗收" in tree("歷史文字"),"selected silent recording")
            record={"before":sample(app_instance.pid)}
            if play:
                click("播放錄音",r"(?m)^\s*(\d+) button 播放錄音")
                life.wait(lambda:"播放中" in tree("歷史狀態"),"silent playback")
            time.sleep(1)
            record["open"]=sample(app_instance.pid)
            click("close button",r"(?m)^\s*(\d+) close button")
            record["closed"]=sample(app_instance.pid);time.sleep(1)
            record["settled"]=sample(app_instance.pid);rows.append(record)
        app_instance.terminate(driver)
    finally:app_instance.cleanup()
    return rows

def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app",type=Path,default=ROOT/"out/v3-build/current.app")
    app=parser.parse_args().app.resolve()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    work=Path(tempfile.mkdtemp(prefix="playback-memory-",dir=ROOT/"out/v3-build"))
    snapshot,audio=history.seed(work);driver=life.build_quit_driver(work)
    result={name:run(app,work,snapshot,audio,driver,flag) for name,flag in [("no_playback",False),("playback",True)]}
    import hashlib
    result["host_sha256"]=hashlib.sha256((app/"Contents/MacOS/SpeakSlow").read_bytes()).hexdigest()
    path=work/"samples.json";path.write_text(json.dumps(result,indent=2)+"\n");print(path)
    for key in ["no_playback","playback"]:
        print(key,[round(r["settled"]["footprint_bytes"]/2**20,2) for r in result[key]])

if __name__=="__main__":main()
