"""Compare both Mac hosts with one system helper and synthetic speech only."""
import argparse
import hashlib
import json
import itertools
import os
from pathlib import Path
import platform
import re
import shutil
import sqlite3
import subprocess
import tempfile
import unicodedata
import wave

ROOT = Path(__file__).resolve().parents[1]
SAMPLES = [
    ("zh-TW", "今天下午三點開會，請把會議記錄存到資料夾。"),
    ("mixed", "今天用 Go 測試中文和 Apple 語音辨識。"),
]
QUALITY_SAMPLES = SAMPLES + [
    ("negation", "請不要刪除昨天的筆記，先保留原本的資料。"),
    ("correction", "會議在星期三，不對，是星期四下午舉行。"),
    ("date-time", "日期是十月十二日，時間是下午兩點四十五分。"),
    ("quantity", "第一批有二十四箱，第二批減少三箱，總數請再核對。"),
    ("mixed-software", "請在 Mac 上打開 SQLite 資料庫，再檢查 Go 的輸出。"),
    ("mixed-communications", "收到 email 之後，用 Wi-Fi 同步這份報告。"),
]
VOICES = ["Eddy (中文（台灣）)", "Meijia (中文（台灣）)"]
# Compare plain ASR results without surfacing the utterance on stdout or argv.
LEGACY = """
const {AppleSpeechManager}=require('./src/helpers/appleSpeechManager.js');
const fs=require('node:fs');
(async()=>{
 const m=new AppleSpeechManager({helperPath:process.argv[1]});
 try {
  const r=await m.transcribeAudio(fs.readFileSync(process.argv[2]));
  let final;
  if (process.argv[3]==='quality') {
   const TextUtilityService=require('./src/helpers/textUtilityService');
   const {SpeechEngineManager}=require('./src/helpers/speechEngineManager');
   // The paired candidate also has a fresh profile and an empty user dictionary.
   const database={getSetting:(_key,fallback)=>fallback};
   const engine=new SpeechEngineManager({database, sherpa:{}, apple:m, textUtilities:new TextUtilityService(database)});
   final=(await engine.processApple({text:r.text},{kind:'file'})).text;
  }
  process.stdout.write(JSON.stringify({text:r.text,final,finalMs:r.timings.audioEndToFinalMs}));
 } finally {await m.dispose();}
})().catch(()=>process.exit(1));
"""

def run(args, **kw):
    return subprocess.run(args, cwd=ROOT, capture_output=True, check=True, **kw).stdout

def normalize(text):
    return "".join(c for c in unicodedata.normalize("NFKC", text).lower() if c.isalnum())

def distance(a, b):
    row = list(range(len(b) + 1))
    for i, left in enumerate(a):
        new = [i + 1]
        for j, right in enumerate(b):
            new.append(min(new[-1] + 1, row[j + 1] + 1, row[j] + (left != right)))
        row = new
    return row[-1]

def main():
    parser = argparse.ArgumentParser(__doc__)
    parser.add_argument("--rounds", type=int, default=3)
    parser.add_argument("--app", type=Path, default=ROOT / "out/v3-build/current.app")
    parser.add_argument("--corpus", choices=("smoke","quality"), default="smoke")
    parser.add_argument("--legacy-node-modules",type=Path,
                        help="existing node_modules with the 2.x opencc-js dependency for quality comparisons")
    args = parser.parse_args()
    if args.rounds < 1:
        parser.error("--rounds must be positive")
    app = args.app.resolve()
    helper = app / "Contents/Resources/apple-speech"
    host = app / "Contents/MacOS/SpeakSlow"
    directory = Path(tempfile.mkdtemp(prefix="run-", dir=ROOT / "out/v3-build"))
    profile = directory / "candidate"
    samples = []
    legacy_env = os.environ.copy()
    if args.legacy_node_modules:
        legacy_env["NODE_PATH"] = str(args.legacy_node_modules.resolve())
    converter_digest = None
    if args.corpus == "quality":
        resolved = run(["node","-p","require.resolve('opencc-js',{paths:[require('path').dirname(require.resolve('./src/helpers/textUtilityService'))]})"],
                       text=True, env=legacy_env).strip()
        converter_digest = hashlib.sha256(Path(resolved).read_bytes()).hexdigest()
    cases, voices = (QUALITY_SAMPLES, VOICES) if args.corpus == "quality" else (SAMPLES, VOICES[:1])
    for (label, utterance), voice in itertools.product(cases, voices):
        wav = directory / (label + ("" if args.corpus=="smoke" else "-"+voice.split()[0]) + ".wav")
        run(["say", "-v", voice, "-o", wav, "--data-format=LEI16@16000"], input=utterance.encode())
        audio_digest = hashlib.sha256(wav.read_bytes()).hexdigest()
        with wave.open(str(wav)) as audio:
            frames = audio.getnframes()
            assert frames > 1600 and (audio.getframerate(), audio.getsampwidth(), audio.getnchannels()) == (16000, 2, 1)
        reference = normalize(utterance)
        for i in range(args.rounds):
            def legacy():
                return json.loads(run(["node", "-e", LEGACY, helper, wav, args.corpus], env=legacy_env))
            def candidate():
                output = run([host, "-profile", profile, "-transcribe", wav], text=True)
                metrics = dict(re.findall(r"(\w+)=([\w.]+)", output))
                assert metrics["history_committed"] == "true" and int(metrics["pcm_bytes"]) == 2 * frames
                with sqlite3.connect(profile / "candidate.sqlite3") as db:
                    expected = len(samples)+1
                    assert db.execute("SELECT count(*) FROM transcriptions").fetchone()[0] == expected
                    assert db.execute("SELECT count(*),count(DISTINCT transcription_id) FROM recording_commits").fetchone() == (expected,expected)
                    raw, final = db.execute("SELECT t.raw_text,t.text FROM transcriptions t JOIN recording_commits c ON c.transcription_id=t.id ORDER BY t.id DESC LIMIT 1").fetchone()
                return raw, final, int(metrics["eof_to_commit_us"]) / 1000
            # Alternate order. Each host and helper is a fresh process. The
            # system model cache is shared and never forcibly flushed.
            legacy_first = len(samples) % 2 == 0
            if legacy_first:
                old = legacy()
                text, final, ms = candidate()
            else:
                text, final, ms = candidate()
                old = legacy()
            samples.append(dict(corpus=label, voice=voice, repeat=i+1, frames=frames, reference_chars=len(reference),
                wav_sha256=audio_digest, reference_sha256=hashlib.sha256(reference.encode()).hexdigest(),
                first_host="js" if legacy_first else "go",
                candidate_errors=distance(normalize(text), reference),
                legacy_errors=distance(normalize(old["text"]), reference),
                equal_normalized=normalize(text) == normalize(old["text"]),
                candidate_eof_to_commit_ms=ms, legacy_audio_end_to_asr_ms=old["finalMs"]))
            if args.corpus == "quality":
                samples[-1].update(candidate_final_errors=distance(normalize(final),reference),
                                   legacy_final_errors=distance(normalize(old["final"]),reference),
                                   equal_final_normalized=normalize(final)==normalize(old["final"]),
                                   equal_final_exact=final==old["final"])
    go = os.getenv("GO") or shutil.which("go") or ROOT/"out/v3-tools/go/bin/go"
    revision = None
    if shutil.which(str(go)):
        build_info = run([go,"version","-m",host], text=True)
        match = re.search(r"vcs.revision=([0-9a-f]+)",build_info)
        revision = match.group(1) if match else None
    report = dict(host=platform.mac_ver()[0], arch=platform.machine(), revision=revision,
        harness_revision=run(["git","rev-parse","HEAD"],text=True).strip(), suite=args.corpus,
        manager_sha256=hashlib.sha256((ROOT/"src/helpers/appleSpeechManager.js").read_bytes()).hexdigest(),
        candidate_apple_profile="dictation", legacy_apple_profile="accurate", locale="zh-TW", legacy_converter_sha256=converter_digest,
        legacy_file_policy_sha256=hashlib.sha256((ROOT/"src/helpers/speechEngineManager.js").read_bytes()).hexdigest(),
        legacy_text_utility_sha256=hashlib.sha256((ROOT/"src/helpers/textUtilityService.js").read_bytes()).hexdigest(),
        helper_sha256=hashlib.sha256(helper.read_bytes()).hexdigest(),
        binary_sha256=hashlib.sha256(host.read_bytes()).hexdigest(),
        bundle_bytes=sum(f.stat().st_size for f in app.rglob("*") if f.is_file()),
        scope="accelerated TTS file input, shared OS caches, no microphone, no target-field timing", samples=samples)
    path = directory / "measurements.json"
    path.write_text(json.dumps(report, ensure_ascii=False, indent=2)+"\n")
    print(path)
    print(f"paired_runs={len(samples)} normalized_matches={sum(s['equal_normalized'] for s in samples)}")

if __name__ == "__main__":
    main()
