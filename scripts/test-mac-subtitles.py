"""Exercise the packaged SRT window with generated audio and a delayed QuickTime audio track."""
import argparse
from hashlib import sha256
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import importlib.util
import json
import os
from pathlib import Path
import re
import signal
import sqlite3
import struct
import subprocess
import tempfile
import threading
import wave

ROOT=Path(__file__).resolve().parents[1]
spec=importlib.util.spec_from_file_location("session",ROOT/"scripts/test-mac-session-result.py")
session=importlib.util.module_from_spec(spec)
spec.loader.exec_module(session)
life=session.life

def checked(args,**kwargs):
    return subprocess.run(args,check=True,capture_output=True,**kwargs).stdout

def write_wav(path,pcm):
    with wave.open(str(path),"wb") as f:
        f.setparams((1,2,16000,0,"NONE","not compressed"));f.writeframes(pcm)

def fixtures(work):
    blocks=[]
    for i,text in enumerate(("今天下午三點開會，請把筆記帶來。","下一段是 Go 和 Apple 的測試結果。")):
        path=work/f"tts-{i}.wav"
        checked(["say","-v","Meijia (中文（台灣）)","-o",path,"--data-format=LEI16@16000"],input=text.encode())
        with wave.open(str(path)) as f: blocks.append(f.readframes(f.getnframes()))
    pcm=blocks[0].ljust(64*32000,b"\0")+blocks[1]
    audio=work/"two.wav";write_wav(audio,pcm)
    video=work/"source.mov"
    checked(["ffmpeg","-loglevel","error","-f","lavfi","-i","color=c=black:s=16x16:r=1:d=78",
             "-itsoffset","3","-i",audio,"-map","0:v","-map","1:a","-c:v","h264","-c:a","pcm_s16le",video])
    silent=work/"picture.mov"
    checked(["ffmpeg","-loglevel","error","-i",video,"-map","0:v","-c","copy",silent])
    return video,silent,audio,pcm

LEGACY="""
const {AppleSpeechManager}=require('./src/helpers/appleSpeechManager');
const {SpeechEngineManager}=require('./src/helpers/speechEngineManager');
const TextUtilityService=require('./src/helpers/textUtilityService');
const m=new AppleSpeechManager({helperPath:process.argv[1]});
(async()=>{
 const db={getSetting:(_,v)=>v};
 const engine=new SpeechEngineManager({database:db,sherpa:{},apple:m,textUtilities:new TextUtilityService(db)});
 try {
  const r=await m.transcribeAudio(require('fs').readFileSync(process.argv[2]),{appleProfile:'accurate'});
  const result=await engine.processApple(r,{kind:'file'});
  process.stdout.write(JSON.stringify(result.segments));
 } finally {await m.dispose()}
})().catch(()=>process.exit(1));
"""
def stamp(sec):
    ms=int(sec*1000+0.5)
    return f"{ms//3600000:02}:{ms//60000%60:02}:{ms//1000%60:02},{ms%1000:03}"

def run(app,work,modules):
    resources=app/"Contents/Resources"
    video,silent,aligned,pcm=fixtures(work)
    source_digest=sha256(video.read_bytes()).digest()
    decoded=checked(["/bin/bash","-c",'exec "$1" mov 3<"$2"',"decode",resources/"media-pcm",video])
    assert decoded[:4]==b"SSP1" and int.from_bytes(decoded[4:8],"little")==16000 and int.from_bytes(decoded[8:16],"little")==48000 and decoded[16:]==pcm
    # At native 44.1 kHz, first and last stereo frames must survive equal-weight downmix.
    edge=work/"edges.wav"
    frame_count=88223
    with wave.open(str(edge),"wb") as f:
        f.setparams((2,2,44100,0,"NONE","not compressed"))
        f.writeframes(struct.pack("<hh",12000,4000)+bytes(4*(frame_count-2))+struct.pack("<hh",-9000,-3000))
    def decode_file(path):
        data=checked(["/bin/bash","-c",'exec "$1" "$2" 3<"$3"',"decode",resources/"media-pcm",path.suffix[1:],path])
        assert data[:4]==b"SSP1"
        assert int.from_bytes(data[8:16],"little")==0
        return int.from_bytes(data[4:8],"little"),data[16:]
    rate,edges=decode_file(edge)
    assert rate==44100 and edges==struct.pack("<h",8000)+bytes(2*(frame_count-2))+struct.pack("<h",-6000)
    aac=work/"audio.m4a"
    checked(["ffmpeg","-loglevel","error","-i",edge,"-c:a","aac","-movie_timescale","44100",aac])
    rate,lossy=decode_file(aac)
    assert rate==44100 and abs(len(lossy)//2-frame_count)<=1
    rate_edges=[]
    for src_rate,dst_rate in ((4000,8000),(192000,96000)):
        path=work/f"edge-{src_rate}.wav"
        samples=src_rate+src_rate//10
        pulse=src_rate//100
        with wave.open(str(path),"wb") as f:
            f.setparams((1,2,src_rate,0,"NONE","not compressed"))
            f.writeframes(struct.pack("<h",6000)*pulse + bytes(2*(samples-2*pulse)) + struct.pack("<h",-6000)*pulse)
        hz,out=decode_file(path)
        assert hz==dst_rate and len(out)==2*round(samples*dst_rate/src_rate)
        assert max(v[0] for v in struct.iter_unpack("<h",out[:hz//50]))>5000
        assert min(v[0] for v in struct.iter_unpack("<h",out[-(hz//50):])) < -5000
        rate_edges.append({"source_rate":src_rate,"sent_rate":hz,"frames":len(out)//2})
    env=os.environ.copy()
    if modules:env["NODE_PATH"]=str(modules)
    segments=json.loads(checked(["node","-e",LEGACY,resources/"apple-speech",aligned],env=env,cwd=ROOT))
    assert len(segments)>=2 and any(s["start"]>60 for s in segments) and all(s["end"]>s["start"] for s in segments)
    def expected(offset):
        return "\n\n".join(f"{i}\n{stamp(s['start']+offset)} --> {stamp(s['end']+offset)}\n{s['text']}" for i,s in enumerate(segments,1))+"\n"
    reference=expected(3)
    requests=[]
    class Handler(BaseHTTPRequestHandler):
        def log_message(self,*args):pass
        def do_GET(self):
            requests.append(1);self.send_error(403)
        def do_POST(self):
            requests.append(1);self.send_error(503)
    server=ThreadingHTTPServer(("127.0.0.1",0),Handler)
    threading.Thread(target=server.serve_forever,daemon=True).start()
    # A remote media reference must not fetch even a loopback segment.
    for suffix in ("m3u8","mov"):
        playlist=work/("playlist."+suffix)
        playlist.write_text(f"#EXTM3U\n#EXT-X-TARGETDURATION:3\n#EXTINF:3,\nhttp://127.0.0.1:{server.server_port}/segment.ts\n#EXT-X-ENDLIST\n")
        denied=subprocess.run(["/bin/bash","-c",'exec "$1" "$2" 3<"$3"',"decode",
                               resources/"media-pcm",suffix,playlist],capture_output=True,timeout=10)
        assert denied.returncode!=0 and not requests
    driver=life.build_quit_driver(work)
    profile=work/"candidate";profile.mkdir()
    with sqlite3.connect(profile/"candidate.sqlite3") as db:
        db.execute("CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME)")
        db.executemany("INSERT INTO settings(key,value) VALUES(?,?)",[(k,json.dumps(v)) for k,v in {
            "enable_ai_optimization":True,"ai_provider":"custom","ai_base_url":f"http://127.0.0.1:{server.server_port}/v1",
            "ai_model":"fixture","ai_api_key":"fixture","save_audio":True,"paste_after_transcription":True,
            "auto_enter_after_paste":True,"hotkey_enabled":{"typeless-recording":False,"copy-last":False}}.items()])
    live=session.launch(app,profile,[]);pid=f"pid:{live.pid}";window=[]
    def tree(label):
        return life.orca_ui("get-app-state","--app",pid,*window,"--query",label,"--no-screenshot")["snapshot"]["treeText"]
    def index(label,kind):
        m=re.search(r"(?m)^\s*(\d+) "+kind+r"(?: \(settable\))? "+re.escape(label)+r"(?:[,\s]|$)",tree(label))
        return m.group(1) if m else None
    def click(label):
        idx=life.wait(lambda:index(label,"button"),"control "+label)
        life.orca_ui("click","--app",pid,*window,"--element-index",idx,"--no-screenshot")
    def field(label,value):
        idx=life.wait(lambda:index(label,"(?:text field|text entry area)"),"field "+label)
        life.orca_ui("set-value","--app",pid,*window,"--element-index",idx,"--value",str(value),"--no-screenshot")
    def status(value):
        life.wait(lambda:value in tree("字幕狀態"),"subtitle status "+value,40)
    def helpers():
        return {Path(cmd).name:child for child,(parent,cmd) in life.processes().items() if parent==live.pid and Path(cmd).parent==resources}
    try:
        click("字幕匯出")
        w=life.orca_ui("wait","--app",pid,"--window-title","SpeakSlow 3 · 字幕匯出","--timeout","10000")["windows"][0]
        window=["--window-id",str(w["id"])]
        field("來源媒體",aligned);click("產生字幕");status("字幕已就緒")
        flat=work/"audio.srt";field("字幕目的地",flat);click("儲存 SRT");status("字幕已儲存")
        assert flat.read_bytes()==expected(0).encode()
        field("來源媒體",video);click("產生字幕");status("字幕已就緒")
        assert stamp(segments[0]["start"]+3) in tree("字幕預覽")
        dest=work/"exported.srt"
        field("字幕目的地",dest);click("儲存 SRT");status("字幕已儲存")
        assert dest.read_bytes()==reference.encode()
        # Confirm replacement only for this disposable output. A change after
        # the sheet is shown must be rejected before writing a new file.
        dest.write_bytes(b"previous fixture")
        click("儲存 SRT")
        def sheet(label):
            result=life.orca_ui("wait","--app",pid,"--text","取代既有字幕檔","--timeout","8000")
            text=life.orca_ui("get-app-state","--app",pid,"--query",label,"--no-screenshot")["snapshot"]["treeText"]
            match=re.search(r"(?m)^\s*(\d+) button "+label+r"(?:[,\s]|$)",text)
            if not match:raise RuntimeError("missing confirmation button")
            life.orca_ui("click","--app",pid,"--element-index",match.group(1),"--no-screenshot")
        sheet("取消")
        assert dest.read_bytes()==b"previous fixture"
        click("儲存 SRT")
        life.orca_ui("wait","--app",pid,"--text","取代既有字幕檔","--timeout","8000")
        dest.write_bytes(b"changed while confirming fixture")
        sheet("取代");status("目的檔案已變更")
        assert dest.read_bytes()==b"changed while confirming fixture"
        click("儲存 SRT");sheet("取代");status("字幕已儲存")
        assert dest.read_bytes()==reference.encode()
        field("來源媒體",silent);click("產生字幕");status("無法解碼音軌")
        assert "disabled" in tree("儲存 SRT").lower() and dest.read_bytes()==reference.encode()
        long,_=life.fixtures(work)
        for mode in ("cancel","helper_death","decoder_timeout","close","quit"):
            field("來源媒體",long);click("產生字幕")
            def active():
                found=helpers()
                return found if "apple-speech" in found and "media-pcm" in found else None
            owned=life.wait(active,"subtitle helpers")
            if mode=="cancel":
                click("取消辨識");status("已取消字幕辨識")
            elif mode=="helper_death":
                os.kill(owned["apple-speech"],signal.SIGKILL)
                status("Apple 語音服務已中斷")
            elif mode=="decoder_timeout":
                os.kill(owned["media-pcm"],signal.SIGSTOP);status("媒體解碼逾時")
            elif mode=="close":
                close=re.search(r"(?m)^\s*(\d+) close button",tree("close button")).group(1)
                life.orca_ui("click","--app",pid,*window,"--element-index",close,"--no-screenshot")
            else:
                live.terminate(driver)
            def released():
                ps=life.processes()
                return all(child not in ps or Path(ps[child][1])!=resources/name for name,child in owned.items())
            life.wait(released,"both captured helper processes exited")
            if mode=="close":
                window=[];click("字幕匯出")
                w=life.orca_ui("wait","--app",pid,"--window-title","SpeakSlow 3 · 字幕匯出","--timeout","10000")["windows"][0]
                window=["--window-id",str(w["id"])]
            if mode!="quit":
                assert "disabled" in tree("儲存 SRT").lower()
        assert not requests and dest.read_bytes()==reference.encode() and sha256(video.read_bytes()).digest()==source_digest
        assert life.query(profile,"SELECT (SELECT count(*) FROM transcriptions),(SELECT count(*) FROM recording_commits),(SELECT count(*) FROM recording_discards)")==[(0,0,0)]
        assert not list((profile/"audio").glob("*.wav"))
        assert not live.active()
    finally:
        live.cleanup();server.shutdown();server.server_close()
    return {"binary_sha256":sha256((app/"Contents/MacOS/SpeakSlow").read_bytes()).hexdigest(),
            "fixture":"generated QuickTime movie with PCM16 track delayed by 3 seconds","frames_exact":len(pcm)//2,
            "cues":len(segments),"cue_milliseconds":[[int((s["start"]+3)*1000+.5),int((s["end"]+3)*1000+.5)] for s in segments],
            "stereo_44100_edge_frames_and_downmix_exact":True,"out_of_range_conversion":rate_edges,"external_reference_requests":0,"aac_native_rate":44100,"aac_frames":len(lossy)//2,
            "overwrite_cancel_and_stale_target_verified":True,"decoder_timeout_released_helpers":True,
            "audio_srt_bytes_match_v2":True,"movie_cues_include_native_48000_frame_offset":True,"later_cue_after_60s":True,"missing_track_failed":True,"cancel_released_helpers":True,
            "helper_death_preserved_export":True,"polish_requests":0,"close_and_quit_released_both_helpers":True,"source_unchanged":True,"history_rows":0,"receipts":0}
if __name__=="__main__":
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--app",type=Path,required=True);parser.add_argument("--legacy-node-modules",type=Path)
    args=parser.parse_args()
    assert any(p["id"]=="accessibility" and p["status"]=="granted" for p in life.orca_ui("permissions")["permissions"])
    with tempfile.TemporaryDirectory(prefix="subtitle-",dir=ROOT/"out/v3-build") as temp:
        print(json.dumps(run(args.app.resolve(),Path(temp),args.legacy_node_modules),indent=2))
