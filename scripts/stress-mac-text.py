"""Launch the same real conversion test in 96 fresh Go race-test hosts."""
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import subprocess
import sys

def main():
    if len(sys.argv) != 3:
        raise SystemExit("usage: stress-mac-text.py TEST_BINARY APP_RESOURCES")
    binary, resources = map(Path,sys.argv[1:])
    env = dict(os.environ, SPEAKSLOW_TEST_TEXT_RESOURCES=str(resources.resolve()),
               GORACE="atexit_sleep_ms=0")
    env.pop("SPEAKSLOW_TEST_APP_RESOURCES",None)
    def launch(_):
        result = subprocess.run([binary.resolve(),"-test.v","-test.run=^TestTaiwanConversionPolicy$"],
                                env=env, capture_output=True, timeout=30)
        if result.returncode:
            return str(result.returncode)
        return "passed" if b"--- PASS: TestTaiwanConversionPolicy" in result.stdout else "unverified"
    with ThreadPoolExecutor(3) as workers:
        counts = Counter(workers.map(launch,range(96)))
    print(json.dumps({"launches":96,"concurrency":3,"outcomes":counts}))
    if counts["passed"]!=96: raise SystemExit(1)

if __name__ == "__main__":
    main()
