"""Build an isolated native Windows or Linux candidate, using the existing Sherpa onedir build."""
import argparse
import json
import os
from pathlib import Path
import platform
import shutil
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]
FILES = {
    "sherpa-onnx-paraformer-zh-2023-09-14": ["model.int8.onnx", "tokens.txt"],
    "sherpa-onnx-paraformer-zh-small-2024-03-09": ["model.int8.onnx", "tokens.txt"],
    "sherpa-onnx-punct-ct-transformer-zh-en-vocab272727-2024-04-12-int8": ["model.int8.onnx", "tokens.json"],
    "": ["silero_vad.onnx"],
}

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--backend", type=Path, default=ROOT / "build_pyi/dist/sherpa_server")
    parser.add_argument("--models", type=Path, default=ROOT / "poc-sherpa")
    args = parser.parse_args()
    system = platform.system()
    if system not in {"Windows", "Linux"}:
        parser.error("build on the target Windows or Linux host")
    ext = ".exe" if system == "Windows" else ""
    backend = args.backend / ("sherpa_server" + ext)
    if not backend.is_file() or not (args.backend / "_internal").is_dir():
        parser.error("build the native PyInstaller onedir backend first")
    for folder, names in FILES.items():
        for name in names:
            source = args.models / folder / name
            if not source.is_file() or source.stat().st_size == 0:
                parser.error(f"missing model asset {folder}/{name}")
    build = ROOT / "out/v3-build"
    build.mkdir(parents=True, exist_ok=True)
    dest = Path(tempfile.mkdtemp(prefix=system.lower()+"-", dir=build))
    resources = dest / "resources"
    resources.mkdir()
    host = dest / ("SpeakSlow" + ext)
    flags = ["-ldflags", "-H=windowsgui -extldflags=-Wl,--subsystem,windows"] if system == "Windows" else []
    subprocess.run([os.environ.get("GO", "go"), "build", "-mod=readonly", "-trimpath", *flags, "-o", host, "."],
                   cwd=ROOT / "desktop", check=True)
    shutil.copy2(backend, resources)
    # Materialize files before links. Some shared volumes cannot apply link
    # metadata until a relative target exists. PyInstaller needs the links.
    library = args.backend / "_internal"
    target_lib = resources / "_internal"
    shutil.copytree(library, target_lib, ignore=lambda d, names: [
        name for name in names if (Path(d) / name).is_symlink()])
    for link in library.rglob("*"):
        if link.is_symlink():
            target = os.readlink(link)
            if not link.resolve(strict=True).is_relative_to(library.resolve()):
                raise ValueError("backend library link points outside the package")
            (target_lib / link.relative_to(library)).symlink_to(target, target_is_directory=link.is_dir())
    for folder, names in FILES.items():
        target = resources / "poc-sherpa" / folder
        target.mkdir(parents=True, exist_ok=True)
        for name in names:
            shutil.copy2(args.models / folder / name, target)
    print(json.dumps({"platform": system, "arch": platform.machine(), "candidate": str(dest)}))

if __name__ == "__main__":
    main()
