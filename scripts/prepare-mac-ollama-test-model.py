"""Provision one pinned public test model in a new workspace-only directory, independently of the app."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import subprocess

ROOT=Path(__file__).resolve().parents[1]
TAG="135m-instruct-q4_K_M"
DIGEST="fd316850965252d917ac2bf811adef10ba91e129e5f2809f2a24a8501ff73e4f"
ORIGIN="https://registry.ollama.ai/v2/library/smollm2"

def fetch(url,path):
    subprocess.run(["/usr/bin/curl","--proto","=https","--proto-redir","=https","--retry","2",
                    "--connect-timeout","8","--max-time","180","--fail","--location","--silent",
                    "--show-error","--output",path,url],check=True)

def digest(path):
    with path.open("rb") as f:return hashlib.file_digest(f,"sha256").hexdigest()

def main():
    parser=argparse.ArgumentParser(description=__doc__);parser.add_argument("--destination",type=Path,required=True)
    target=parser.parse_args().destination.resolve()
    if not target.is_relative_to(ROOT/"out/v3-build"):raise ValueError("select a new worktree out/v3-build directory")
    target.mkdir(mode=0o700)
    manifest=target/"manifest.json"
    fetch(f"{ORIGIN}/manifests/{TAG}",manifest)
    if digest(manifest)!=DIGEST:raise RuntimeError("public test manifest changed")
    doc=json.loads(manifest.read_bytes());blobs=target/"models/blobs";blobs.mkdir(parents=True)
    layers=[doc["config"],*doc["layers"]]
    for item in layers:
        value=item["digest"]
        if not re.fullmatch(r"sha256:[0-9a-f]{64}",value):raise RuntimeError("invalid public layer descriptor")
        path=blobs/value.replace(":","-")
        fetch(f"{ORIGIN}/blobs/{value}",path)
        if path.stat().st_size!=item["size"] or digest(path)!=value[7:]:raise RuntimeError("public test layer changed")
    name=target/"models/manifests/registry.ollama.ai/library/smollm2"/TAG
    name.parent.mkdir(parents=True);name.write_bytes(manifest.read_bytes())
    print(json.dumps(dict(source=f"{ORIGIN}/manifests/{TAG}",manifest_sha256=DIGEST,
                          model="smollm2:"+TAG,verified_layers=len(layers),
                          layer_bytes=sum(x["size"] for x in layers)),indent=2))

if __name__=="__main__":main()
