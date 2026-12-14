"""Linux CI only. Run under a private Xvfb display with a generated speech WAV.

xvfb-run -a python3 test-go-x11.py PACKAGED_HOST SYNTHETIC_WAV NEW_REPORT.json
"""
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import sys
import tempfile
import time

def db_rows(profile):
    path = profile / "candidate.sqlite3"
    with sqlite3.connect(f"file:{path}?mode=ro", uri=True) as conn:
        return conn.execute("SELECT t.text,c.job_id FROM transcriptions t JOIN recording_commits c ON t.id=c.transcription_id ORDER BY t.id").fetchall()

def receiver(profile, result):
    import tkinter as tk
    root = tk.Tk()
    root.title("SpeakSlow CI receiver")
    field = tk.StringVar()
    entry = tk.Entry(root, textvariable=field, width=80)
    entry.pack(); entry.focus_force()
    def changed(*_):
        received = time.monotonic_ns()
        rows = db_rows(profile)
        current = field.get()
        data = {"chars": len(current), "received_ns": received,
                "matches": len(rows) == 1 and rows[0][0] == current}
        temporary = result.with_suffix(".tmp")
        temporary.write_text(json.dumps(data))
        temporary.replace(result)
    field.trace_add("write", changed)
    root.mainloop()

def wait(check, seconds=20):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        value = check()
        if value:
            return value
        time.sleep(.05)
    raise RuntimeError("acceptance observation timed out")

def exercise(host, wav, report):
    with tempfile.TemporaryDirectory(prefix="speakslow-x11-") as directory:
        tmp = Path(directory); profile = tmp / "profile"; result = tmp / "field.json"
        sock = tmp / "audio.sock"
        env = dict(os.environ, PULSE_SERVER="unix:"+str(sock), PULSE_SOURCE="v3test.monitor",
                   PULSE_SINK="v3test", LIBGL_ALWAYS_SOFTWARE="1", XDG_SESSION_TYPE="x11",
                   LC_ALL="C.UTF-8")
        def run(*cmd, check=True):
            return subprocess.run(cmd, check=check, env=env, capture_output=True, text=True)
        jobs = []
        def spawn(*cmd):
            child = subprocess.Popen(cmd, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            jobs.append(child)
            return child
        def window(title):
            output = run("xdotool", "search", "--onlyvisible", "--name", title, check=False)
            return next(iter(output.stdout.splitlines()), None)
        def live_pcm(previous):
            files = set((profile / "audio").glob("*.wav")) - previous
            return any(f.stat().st_size >= 32044 for f in files)
        try:
            spawn("pulseaudio", "-n", "--daemonize=no", "--exit-idle-time=-1", "--use-pid-file=no",
                  "--load=module-native-protocol-unix socket="+str(sock)+" auth-anonymous=true",
                  "--load=module-null-sink sink_name=v3test")
            wait(lambda: sock.exists() and run("pactl","info", check=False).returncode == 0)
            app = spawn(host, "-profile", profile)
            wait(lambda: window("SpeakSlow 3")); assert app.poll() is None
            spawn(sys.executable, __file__, "--receiver", profile, result)
            target = wait(lambda: window("^SpeakSlow CI receiver$"))
            run("xdotool", "windowfocus", "--sync", target)
            run("xdotool", "key", "ctrl+alt+space")
            wait(lambda: live_pcm(set()))
            run("paplay", "--device=v3test", wav)
            stopped = time.monotonic_ns()
            run("xdotool", "key", "ctrl+alt+space")
            wait(lambda: result.exists() and json.loads(result.read_text())["matches"], 60)
            received = json.loads(result.read_text())
            old = set((profile / "audio").glob("*.wav"))
            run("xdotool", "key", "ctrl+alt+space")
            wait(lambda: live_pcm(old))
            run("xdotool", "key", "ctrl+alt+Escape")
            wait(lambda: set((profile / "audio").glob("*.wav")) == old)
            assert len(db_rows(profile)) == 1 and json.loads(result.read_text()) == received
            report.write_text(json.dumps({"source": "isolated PulseAudio monitor and Xvfb/Tk receiver",
                "history": 1,"receipts": 1,"received_chars": received["chars"],"field_equals_history": True,
                "stop_command_to_field_ms": (received["received_ns"]-stopped)/1e6,
                "cancel_history_delta": 0, "cancel_field_changes": 0}, indent=2)+"\n")
        finally:
            for p in reversed(jobs):
                if p.poll() is None:
                    p.terminate()
                    try: p.wait(timeout=3)
                    except subprocess.TimeoutExpired: p.kill(); p.wait()

if __name__ == "__main__":
    if sys.argv[1] == "--receiver":
        receiver(*map(Path, sys.argv[2:]))
    else:
        exercise(*[Path(a).resolve() for a in sys.argv[1:]])
