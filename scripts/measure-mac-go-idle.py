"""Sample an isolated 2.1.1 installed process tree and the v3 candidate at idle."""
import argparse
import ctypes
import ctypes.util
import json
import os
from pathlib import Path
import plistlib
import sqlite3
import statistics
import subprocess
import tempfile
import time

ROOT = Path(__file__).resolve().parents[1]
LIBPROC = ctypes.CDLL(ctypes.util.find_library("proc"))
def usage(pid):
    # rusage_info_v4 starts with a 16-byte UUID, followed by uint64 fields.
    buf = (ctypes.c_uint64 * 64)()
    if LIBPROC.proc_pid_rusage(pid, 4, ctypes.byref(buf)):
        return {"pid":pid, "readable":False}
    return {"pid":pid,"readable":True,"rss_bytes":buf[8],"footprint_bytes":buf[9]}

def snapshot(root):
    processes = {}
    for line in subprocess.check_output(["ps","-axo","pid=,ppid=,comm="],text=True).splitlines():
        pid,parent,path=line.strip().split(None,2)
        processes[int(pid)] = (int(parent),Path(path).name)
    owned={root}
    while True:
        children = {p for p,(parent,_) in processes.items() if parent in owned}
        if children <= owned: break
        owned.update(children)
    def row(pid):
        return dict(usage(pid), process=processes[pid][1])
    shared=[row(p) for p,(_,name) in processes.items() if p not in owned and
            any(k in name.lower() for k in ("localspeech","speechrecognition","speechmodel","corespeech","aned"))]
    return {"at_ns":time.monotonic_ns(),"owned":[row(p) for p in sorted(owned) if p in processes],"shared":shared}

def measure(directory, label, exe, args, db_name):
    profile = directory / label
    profile.mkdir(mode=0o700)
    command = [exe, *[arg.format(profile=profile) for arg in args]]
    child = subprocess.Popen(command, cwd=profile, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        deadline=time.monotonic()+20
        db=profile/db_name
        while not db.exists() and child.poll() is None and time.monotonic()<deadline:
            time.sleep(.1)
        if child.poll() is not None or not db.exists(): raise RuntimeError(label+" isolated DB or running host missing")
        with sqlite3.connect(f"file:{db}?mode=ro",uri=True) as conn:
            assert conn.execute("SELECT count(*) FROM transcriptions").fetchone()==(0,)
        time.sleep(8)
        samples=[]
        for _ in range(10):
            if child.poll() is not None: raise RuntimeError(label+" exited during sampling")
            samples.append(snapshot(child.pid)); time.sleep(1)
        return samples
    finally:
        if child.poll() is None:
            child.terminate()
            try: child.wait(timeout=8)
            except subprocess.TimeoutExpired: child.kill();child.wait()

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app", type=Path, default=ROOT/"out/v3-build/current.app")
    app = parser.parse_args().app.resolve()
    old=Path("/Applications/SpeakSlow.app/Contents")
    with (old/"Info.plist").open("rb") as f:
        assert plistlib.load(f)["CFBundleShortVersionString"]=="2.1.1"
    # This build's main.js applies --acceptance-data-dir before constructing its
    # logger and database. Pin its inspected archive before starting it.
    import hashlib
    asar=old/"Resources/app.asar"
    with asar.open("rb") as f:
        digest=hashlib.file_digest(f,"sha256").hexdigest()
    if digest!=EXPECTED_ARCHIVE: raise RuntimeError("recheck isolation in the installed archive before measuring")
    out=Path(tempfile.mkdtemp(prefix="idle-",dir=ROOT/"out/v3-build"))
    current=app/"Contents/MacOS/SpeakSlow"
    collected={}
    for label,exe,args,db in [
        ("v2",old/"MacOS/SpeakSlow",["--acceptance-data-dir={profile}","--user-data-dir={profile}"],"transcriptions.db"),
        ("v3",current,["-profile","{profile}"],"candidate.sqlite3")]:
        collected[label]=measure(out,label,exe,args,db)
    report={"scope":"fresh process, normal startup windows, no recording, 8s settle then ten 1s intervals; system services reported separately",
            "baseline_asar":digest,"candidate_binary":hashlib.sha256(current.read_bytes()).hexdigest(),"samples":collected}
    path=out/"idle.json";path.write_text(json.dumps(report,indent=2)+"\n")
    for label,samples in collected.items():
        if all(all(p["readable"] for p in sample["owned"]) for sample in samples):
            total=[sum(p["footprint_bytes"] for p in sample["owned"]) for sample in samples]
            print(label,"median_owned_footprint_MiB",round(statistics.median(total)/1048576,2))
    print(path)

EXPECTED_ARCHIVE = "3b61eebe2bcc7fdb91173a994bcbd23e258238a898b4dd38421c03bae33156a3"
if __name__=="__main__": main()
