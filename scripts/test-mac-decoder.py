"""Exercise non-native audio through Launch Services using generated audio and private profiles."""
import argparse
import array
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import signal
import shutil
import sqlite3
import subprocess
import tempfile
import time
import wave

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("life", ROOT / "scripts/test-mac-lifecycle.py")
life = importlib.util.module_from_spec(spec)
spec.loader.exec_module(life)


def digest(path):
    with path.open("rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


def make_profile(path):
    path.mkdir(mode=0o700)
    with sqlite3.connect(path / "candidate.sqlite3") as c:
        c.execute("CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)")
        c.executemany("INSERT INTO settings(key,value) VALUES(?,?)", [
            ("save_audio", "true"), ("enable_ai_optimization", "false"),
            ("hotkey_enabled", '{"typeless-recording":false,"copy-last":false}')])
    return path


def afconvert(source, output, fmt, codec, channels):
    subprocess.run(["/usr/bin/afconvert", "-f", fmt, "-d", codec, "-c", str(channels), source, output], check=True)


def sources(work):
    voice = work / "voice.wav"
    subprocess.run(["say", "-v", "Meijia (中文（台灣）)", "-o", voice, "--data-format=LEI16@16000"],
                   input="請在星期四檢查 Apple 的語音記錄。".encode(), check=True)
    with wave.open(str(voice)) as f:
        samples = array.array("h", f.readframes(f.getnframes()))
    stereo = work / "stereo.wav"
    pairs = array.array("h")
    for sample in samples:
        pairs.extend([sample, sample // 2])
    with wave.open(str(stereo), "wb") as f:
        f.setparams((2, 2, 16000, 0, "NONE", "not compressed"))
        f.writeframes(pairs.tobytes())
    long = work / "long.wav"
    with wave.open(str(long), "wb") as f:
        f.setparams((2, 2, 16000, 0, "NONE", "not compressed"))
        f.writeframesraw(pairs.tobytes())
        left = 600 * 64000 - len(pairs) * 2
        zeros = bytes(65536)
        while left:
            n = min(left, len(zeros))
            f.writeframesraw(zeros[:n])
            left -= n
    aiff = work / "long.aiff"
    afconvert(long, aiff, "AIFF", "BEI16@44100", 2)
    return stereo, aiff


def check_codecs(app, work, stereo, driver):
    report = {}
    formats = [("aiff", "AIFF", "BEI16@44100"), ("caf", "caff", "alac@44100"),
               ("wav", "WAVE", "LEI24@48000"), ("m4a", "m4af", "aac@44100"), ("flac", "flac", "flac@44100")]
    # macOS decodes MP3 but does not ship an MP3 encoder. Exercise it when an
    # existing local encoder can generate the fixture. No dependency is installed.
    lame = shutil.which("lame")
    if lame:
        formats.append(("mp3", None, None))
    for ext, fmt, codec in formats:
        source, reference = work / ("input." + ext), work / ("reference-" + ext + ".wav")
        if ext == "mp3":
            subprocess.run([lame, "--silent", "--resample", "44.1", stereo, source], check=True)
        else:
            afconvert(stereo, source, fmt, codec, 2)
        afconvert(source, reference, "WAVE", "LEI16@16000", 1)
        before = digest(source)
        profile = make_profile(work / ("profile-" + ext))
        live = life.Instance(app, profile, [source, reference])
        try:
            sql = "SELECT t.raw_text,t.text,t.audio_path FROM transcriptions t JOIN recording_commits c ON t.id=c.transcription_id ORDER BY t.id"
            rows = life.wait(lambda: (r if len(r := life.query(profile, sql)) == 2 else None),
                             "native input and afconvert reference both committed", 25)
            assert rows[0][0] and rows[0][:2] == rows[1][:2]
            pcm = []
            for _, _, path in rows:
                with wave.open(path) as f:
                    assert (f.getnchannels(), f.getsampwidth(), f.getframerate()) == (1, 2, 16000)
                    pcm.append(array.array("h", f.readframes(f.getnframes())))
            assert len(pcm[0]) == len(pcm[1])
            distance = max(abs(x-y) for x, y in zip(*pcm))
            assert distance <= 1, (ext, distance)
            assert digest(source) == before
            report[ext] = dict(frames=len(pcm[0]), max_pcm16_difference=distance,
                               raw_and_final_equal=True, receipts=2, source_unchanged=True)
            live.terminate(driver)
        finally:
            live.cleanup()
    return report


def interrupt(app, work, source, driver, mode, old):
    profile = make_profile(work / mode)
    live = life.Instance(app, profile, [source])
    decoder = str(app / "Contents/Resources/media-pcm")
    speech = str(app / "Contents/Resources/apple-speech")
    def job():
        children = {name: pid for pid, (parent, name) in life.processes().items() if parent == live.pid}
        files = list((profile / "audio").glob("*.wav"))
        if speech in children and (old or decoder in children) and len(files) == 1 and files[0].stat().st_size > 320044:
            return files[0], children
    count = "SELECT (SELECT count(*) FROM transcriptions),(SELECT count(*) FROM recording_commits)"
    try:
        spool, children = life.wait(job, "owned file decoder/recognizer and over ten seconds of accepted PCM")
        cached = [p.stat().st_size for p in profile.glob("convert-*/audio.wav")]
        if old:
            assert len(cached) == 1 and cached[0] >= 600 * 32000
        else:
            assert not cached
        if mode == "crash":
            live.terminate(driver, abrupt=True)
        else:
            child = children[decoder]
            assert life.processes().get(child) == (live.pid, decoder)
            if mode == "cancel":
                target = "pid:" + str(live.pid)
                data = life.orca_ui("get-app-state", "--app", target, "--query", "取消目前工作", "--no-screenshot")
                button = re.search(r"(?m)^\s*(\d+) button 取消目前工作", data["snapshot"]["treeText"])
                assert button
                life.orca_ui("click", "--app", target, "--element-index", button.group(1), "--no-screenshot")
                life.wait(lambda: life.ui_status(live.pid, "已取消"), "visible cancellation")
                assert not spool.exists()
            elif mode == "changed":
                st = source.stat()
                os.utime(source, ns=(st.st_atime_ns, st.st_mtime_ns + 2_000_000_000))
                life.wait(lambda: life.ui_status(live.pid, "讀取期間來源音檔已變更"), "visible changed source", 45)
            else:
                os.kill(child, signal.SIGSTOP if mode == "timeout" else signal.SIGKILL)
                message = "媒體解碼逾時" if mode == "timeout" else "無法解碼音檔"
                try:
                    life.wait(lambda: life.ui_status(live.pid, message), "visible decoder failure", 45)
                finally:
                    if mode == "timeout" and life.processes().get(child) == (live.pid, decoder):
                        os.kill(child, signal.SIGCONT)
            live.terminate(driver)
    finally:
        live.cleanup()
    life.wait(lambda: all(pid not in life.processes() for pid in children.values()), "owned workers exited")
    assert life.query(profile, count) == [(0, 0)]
    expected = 0 if mode == "cancel" else 1
    for _ in range(2):
        reopened = life.Instance(app, profile, [])
        try:
            life.wait(lambda: life.query(profile, count) == [(expected, expected)], "single recovery decision")
            if expected:
                assert life.query(profile, "SELECT length(raw_text),audio_path FROM transcriptions") == [(0, str(spool))]
                with wave.open(str(spool)) as f:
                    assert f.getnframes() * 2 + 44 == spool.stat().st_size
            reopened.terminate(driver)
        finally:
            reopened.cleanup()
    leftovers = [p.stat().st_size for p in profile.glob("convert-*/audio.wav")]
    assert leftovers == cached
    return dict(staging_wav_bytes_during_work=cached, staging_wav_bytes_after_two_restarts=leftovers,
                recovery_rows=expected, receipts=expected, workers_exited=True)


def history_decoder_failure(app, work, source, driver):
    controls_spec = importlib.util.spec_from_file_location("controls", ROOT / "scripts/test-mac-audio-retention.py")
    controls = importlib.util.module_from_spec(controls_spec)
    controls_spec.loader.exec_module(controls)
    profile = make_profile(work / "history")
    setup = life.Instance(app, profile, [])
    try:
        life.orca_ui("wait", "--app", f"pid:{setup.pid}", "--window-title", "SpeakSlow 3 · 語音輸入", "--timeout", "15000")
        setup.terminate(driver)
    finally:
        setup.cleanup()
    copies = profile / "imported-audio"
    copies.mkdir()
    recording = copies / "saved.aiff"
    shutil.copyfile(source, recording)
    source_hash = digest(recording)
    with sqlite3.connect(profile / "candidate.sqlite3") as c:
        c.execute("INSERT INTO transcriptions(id,raw_text,text,processed_text,audio_path) VALUES(1,?,?,?,?)",
                  ("合成舊原文", "合成舊定稿", "合成舊定稿", str(recording)))
        c.execute("INSERT INTO recording_commits VALUES('synthetic-history',1)")
    fields = "SELECT id,raw_text,text,processed_text,audio_path,updated_at FROM transcriptions"
    initial = life.query(profile, fields)
    live = life.Instance(app, profile, [])
    try:
        ui = controls.Controls(live)
        ui.open("查看歷史", "SpeakSlow 3 · 歷史")
        ui.shows("歷史文字", "合成舊定稿")
        ui.click("重新辨識")
        def children():
            found = {Path(cmd).name: pid for pid, (parent, cmd) in life.processes().items()
                     if parent == live.pid and Path(cmd).parent == app / "Contents/Resources"}
            return found if "apple-speech" in found and "media-pcm" in found else None
        owned = life.wait(children, "history decoder and recognizer")
        assert life.processes().get(owned["media-pcm"]) == (live.pid, str(app / "Contents/Resources/media-pcm"))
        os.kill(owned["media-pcm"], signal.SIGKILL)
        life.wait(lambda: life.ui_status(live.pid, "重新辨識失敗"), "readable history retry failure")
        assert life.query(profile, fields) == initial
        ui.click("重新辨識")
        life.wait(lambda: life.ui_status(live.pid, "已更新原歷史紀錄"), "same-row retry completion", 45)
        updated = life.query(profile, fields)
        assert len(updated) == 1 and updated[0][0] == 1 and updated[0][1] and updated[0][1] != initial[0][1]
        assert updated[0][4] == str(recording) and digest(recording) == source_hash
        assert life.query(profile, "SELECT * FROM recording_commits") == [("synthetic-history", 1)]
        assert not list(profile.glob("convert-*")) and not list((profile / "audio").glob("*.wav"))
        live.terminate(driver)
    finally:
        live.cleanup()
    return dict(failed_retry_preserved_all_fields=True, successful_retry_updated_same_row=True,
                receipts=1, saved_recording_unchanged=True, extra_wavs=0)


def compare_resources(app, previous, work, source):
    spec = importlib.util.spec_from_file_location("usage", ROOT / "scripts/measure-mac-go-idle.py")
    usage = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(usage)
    apps = {"previous": previous, "candidate": app}
    speech = {v: digest(a / "Contents/Resources/apple-speech") for v, a in apps.items()}
    assert speech["candidate"] == speech["previous"]
    result = dict(scope="fresh CLI file job, shared OS caches, accurate zh-TW, save_audio=true",
                  apple_speech_sha256=speech["candidate"], source_sha256=digest(source), runs=[])
    digests = []
    for i, version in enumerate(["previous", "candidate", "candidate", "previous"]):
        profile = make_profile(work / f"run-{i}")
        exe = apps[version] / "Contents/MacOS/SpeakSlow"
        start = time.monotonic_ns()
        samples = []
        with subprocess.Popen([exe, "-profile", profile, "-transcribe", source],
                              stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) as proc:
            try:
                while proc.poll() is None:
                    if time.monotonic_ns() - start > 120 * 10**9:
                        raise TimeoutError("isolated synthetic file run timed out")
                    point = usage.snapshot(proc.pid)
                    sizes = []
                    for path in [*profile.glob("convert-*/audio.wav"), *(profile / "audio").glob("*.wav")]:
                        try:
                            sizes.append((path.parent.name == "audio", path.stat().st_size))
                        except FileNotFoundError:
                            continue
                    point["staging_bytes"] = sum(n for saved, n in sizes if not saved)
                    point["spool_bytes"] = sum(n for saved, n in sizes if saved)
                    samples.append(point)
                    try:
                        proc.wait(timeout=.20)
                    except subprocess.TimeoutExpired:
                        pass
                assert proc.returncode == 0
                elapsed = (time.monotonic_ns() - start) / 10**9
            finally:
                if proc.poll() is None:
                    proc.kill()
                    proc.wait()
        rows = life.query(profile, "SELECT raw_text,text,audio_path FROM transcriptions")
        assert len(rows) == 1 and rows[0][0] and life.query(profile, "SELECT count(*) FROM recording_commits") == [(1,)]
        raw, final, path = rows[0]
        digests.append((hashlib.sha256(raw.encode()).hexdigest(), hashlib.sha256(final.encode()).hexdigest(), digest(Path(path))))
        owned = [sum(p["footprint_bytes"] for p in point["owned"]) for point in samples
                 if point["owned"] and all(p["readable"] for p in point["owned"])]
        result["runs"].append(dict(version=version, binary_sha256=digest(exe), elapsed_s=elapsed, receipts=1,
                                   readable_footprint_samples=len(owned), peak_owned_bytes=max(owned),
                                   peak_staging_bytes=max(p["staging_bytes"] for p in samples),
                                   peak_combined_audio_bytes=max(p["staging_bytes"]+p["spool_bytes"] for p in samples),
                                   samples=samples))
    assert len(set(digests)) == 1 and digest(source) == result["source_sha256"]
    result.update(identical_raw_final_and_saved_wav=True, saved_wav_sha256=digests[0][2])
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app", type=Path, required=True)
    modes = parser.add_mutually_exclusive_group()
    modes.add_argument("--observe-previous", action="store_true")
    modes.add_argument("--compare-to", type=Path, help="measure alternating file jobs against an earlier bundle")
    args = parser.parse_args()
    app = args.app.resolve()
    if not args.observe_previous and not args.compare_to:
        assert any(p["id"] == "accessibility" and p["status"] == "granted"
                   for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="media-input-", dir=ROOT / "out/v3-build") as tmp:
        work = Path(tmp)
        stereo, aiff = sources(work)
        if args.compare_to:
            print(json.dumps(compare_resources(app, args.compare_to.resolve(), work, aiff), indent=2))
            return
        driver = life.build_quit_driver(work)
        before = digest(aiff)
        data = dict(binary_sha256=digest(app / "Contents/MacOS/SpeakSlow"))
        for mode in (["crash"] if args.observe_previous else ["crash", "fault", "cancel", "changed", "timeout"]):
            data[mode] = interrupt(app, work, aiff, driver, mode, args.observe_previous)
        if not args.observe_previous:
            data["codecs"] = check_codecs(app, work, stereo, driver)
            data["history"] = history_decoder_failure(app, work, aiff, driver)
        assert digest(aiff) == before
        print(json.dumps(data, indent=2))


if __name__ == "__main__":
    main()
