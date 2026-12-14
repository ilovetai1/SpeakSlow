"""Pair isolated SpeakSlow processes with an operator-controlled AppKit receipt field."""

import argparse
import hashlib
import importlib.util
import json
from pathlib import Path
import plistlib
import sqlite3
import subprocess
import sys
import tempfile
import time
import uuid

ROOT = Path(__file__).resolve().parents[1]
OUT = ROOT / "out"
spec = importlib.util.spec_from_file_location("idle", ROOT / "scripts/measure-mac-go-idle.py")
idle = importlib.util.module_from_spec(spec)
spec.loader.exec_module(idle)
spec = importlib.util.spec_from_file_location("receipts", ROOT / "scripts/summarize-receiver.py")
receipts = importlib.util.module_from_spec(spec)
spec.loader.exec_module(receipts)
DB_NAMES = {"v2": "transcriptions.db", "v3": "candidate.sqlite3"}
IDS = {"v2": "com.speakslow.app", "v3": "com.speakslow.v3.candidate"}
QUIT = """import AppKit
let a=CommandLine.arguments
guard a.count==4, let pid=Int32(a[1]), let app=NSRunningApplication(processIdentifier:pid),
      app.executableURL?.resolvingSymlinksInPath().path==a[2],app.bundleIdentifier==a[3],
      !app.isTerminated,app.terminate() else {exit(1)}
"""


def digest(path):
    with path.open("rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


def atomic_json(path, data):
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(data, ensure_ascii=False, indent=2) + "\n")
    tmp.replace(path)


def checked(args, **kwargs):
    return subprocess.check_output(args, stderr=subprocess.DEVNULL, **kwargs)


def sql(db, query):
    with sqlite3.connect(db.as_uri() + "?mode=ro", uri=True, timeout=1) as conn:
        return conn.execute(query).fetchall()


def apps_running():
    found = {}
    for line in checked(["ps", "-axo", "pid=,comm="], text=True).splitlines():
        pid, name = line.strip().split(None, 1)
        if Path(name).name == "SpeakSlow":
            found[int(pid)] = name
    return found


def until(fn, description, timeout=20):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        result = fn()
        if result:
            return result
        time.sleep(0.1)
    raise RuntimeError(description)


def identify(app, version):
    contents = app / "Contents"
    plist = plistlib.loads((contents / "Info.plist").read_bytes())
    assert plist["CFBundleIdentifier"] == IDS[version]
    if version == "v2" and (
        plist["CFBundleShortVersionString"] != "2.1.1"
        or digest(contents / "Resources/app.asar") != idle.EXPECTED_ARCHIVE
    ):
        raise ValueError("2.x archive differs from the verified isolated-profile build")
    if version == "v3":
        if not app.is_relative_to(OUT.resolve()) or plist["CFBundleShortVersionString"] != "3.0.0":
            raise ValueError("candidate must be a 3.0 bundle under the worktree out directory")
        checked(["codesign", "--verify", "--deep", "--strict", app])
    exe = contents / "MacOS" / plist["CFBundleExecutable"]
    helper = contents / "Resources/apple-speech"
    evidence = dict(
        bundle_id=IDS[version],
        version=plist["CFBundleShortVersionString"],
        host_sha256=digest(exe),
        helper_sha256=digest(helper),
    )
    if version == "v2":
        evidence["asar_sha256"] = idle.EXPECTED_ARCHIVE
    return exe, evidence


def probe(app):
    commands = [{"id": "1", "op": "hello"}, {"id": "2", "op": "probe", "profile": "accurate"}]
    data = checked(
        [app / "Contents/Resources/apple-speech"],
        input="".join(json.dumps(c) + "\n" for c in commands),
        text=True,
        timeout=20,
    )
    replies = {r.get("id"): r for r in map(json.loads, data.splitlines())}
    if not all(replies.get(k, {}).get("success") is True for k in ("1", "2")):
        raise RuntimeError("Apple asset probe failed")
    result = replies["2"]["result"]
    if (
        replies["1"]["result"].get("protocol") != 2
        or result.get("state") != "ready"
        or result.get("locale") != "zh-TW"
    ):
        raise RuntimeError("zh-TW accurate Apple assets not ready")
    return dict(protocol=2, state="ready", locale="zh-TW", profile="accurate")


def seed(db, listen):
    db.parent.mkdir(mode=0o700)
    values = {
        "typeless_trigger": "altRight",
        "mic_device_id": "default",
        "v3_microphone_uid": "",
        "hotkey_enabled": {
            "typeless-recording": listen,
            "copy-last": False,
            "show-window": False,
            "toggle-command-mode": False,
        },
        "asr_engine": "apple",
        "language": "zh-TW",
        "apple_response_profile": "accurate",
        "convert_transcription": True,
        "enable_ai_optimization": False,
        "ai_provider": "apple_on_device",
        "save_audio": False,
        "paste_after_transcription": True,
        "auto_enter_after_paste": False,
        "enable_streaming_mode": False,
        "context_aware_polishing_enabled": False,
        "local_correction_learning_enabled": False,
    }
    with sqlite3.connect(db) as conn:
        conn.execute(
            "CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT,updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)"
        )
        conn.executemany(
            "INSERT INTO settings(key,value) VALUES(?,?)", [(k, json.dumps(v)) for k, v in values.items()]
        )
    return values


def conditions_match(db, expected):
    # Scope the read to known non-secret keys. Never export raw settings.
    try:
        with sqlite3.connect(db.as_uri() + "?mode=ro", uri=True, timeout=1) as c:
            got = {
                k: json.loads(v)
                for k, v in c.execute(
                    "SELECT key,value FROM settings WHERE key IN (" + ",".join("?" for _ in expected) + ")",
                    tuple(expected),
                )
            }
        return got == expected
    except (sqlite3.Error, ValueError):
        return False


def db_identity(db):
    info = db.stat()
    return [info.st_dev, info.st_ino]


class Host:
    def __init__(self, app, exe, profile, version):
        self.exe = exe
        self.db = profile / DB_NAMES[version]
        self.version = version
        args = (
            ["-profile", str(profile)]
            if version == "v3"
            else ["--acceptance-data-dir=" + str(profile), "--user-data-dir=" + str(profile)]
        )
        self.command = " ".join([str(exe), *args])
        old = apps_running()
        checked(["open", "-g", "-n", "-a", app, "--args", *args], timeout=15)
        self.pid = until(
            lambda: next(
                (
                    pid
                    for pid, name in apps_running().items()
                    if pid not in old and name == str(exe) and self.matches(pid)
                ),
                None,
            ),
            "new process with exact test profile not found",
        )

    def matches(self, pid):
        p = subprocess.run(["ps", "-ww", "-p", str(pid), "-o", "command="], capture_output=True, text=True)
        return p.returncode == 0 and p.stdout.strip() == self.command

    def attached(self):
        if not self.matches(self.pid):
            return False
        p = subprocess.run(
            ["/usr/sbin/lsof", "-a", "-p", str(self.pid), "-Fn", self.db], capture_output=True, text=True
        )
        return p.returncode == 0 and any(line == "n" + str(self.db) for line in p.stdout.splitlines())

    def quit(self, driver):
        if not self.matches(self.pid):
            return False
        checked([driver, str(self.pid), self.exe, IDS[self.version]], timeout=5)
        until(lambda: not self.matches(self.pid), "owned host did not finish normal Quit", 30)
        return True


def launch_order(pairs):
    return [v for i in range(pairs) for v in (("v2", "v3") if i % 2 == 0 else ("v3", "v2"))]


def build_tools(directory):
    bundle = directory / "SpeakSlow Receipt Target.app"
    contents = bundle / "Contents"
    (contents / "MacOS").mkdir(parents=True)
    (contents / "Info.plist").write_bytes(
        plistlib.dumps(
            dict(
                CFBundleIdentifier="com.speakslow.acceptance.receiver",
                CFBundleExecutable="receiver",
                CFBundleName="SpeakSlow Receipt Target",
                CFBundlePackageType="APPL",
                CFBundleVersion="1",
                CFBundleShortVersionString="1.0",
                LSMinimumSystemVersion="27.0",
            )
        )
    )
    receiver = contents / "MacOS/receiver"
    driver = directory / "quit"
    swift = directory / "quit.swift"
    swift.write_text(QUIT)
    for src, out in [(ROOT / "scripts/mac-dictation-receiver.swift", receiver), (swift, driver)]:
        checked(["xcrun", "swiftc", "-O", "-module-cache-path", OUT / "v3-build/swift-cache", src, "-o", out])
    checked(["codesign", "--force", "--sign", "-", bundle])
    checked(["codesign", "--verify", "--strict", bundle])
    return receiver, driver


def observe_receiver(receiver, args, host, resources, manual):
    # Stream samples to disk so long operator sessions retain a bounded host
    # sampler. Shared system services stay separate from the app process tree.
    with resources.open("x") as stream:

        def sample():
            if not host.matches(host.pid):
                return
            row = idle.snapshot(host.pid)
            stream.write(json.dumps(row, separators=(",", ":")) + "\n")
            stream.flush()

        sample()
        if not manual:
            return
        proc = subprocess.Popen([receiver, "--series", *args], cwd=ROOT)
        try:
            while True:
                try:
                    code = proc.wait(timeout=1)
                except subprocess.TimeoutExpired:
                    sample()
                    continue
                if code != 0:
                    raise RuntimeError("接收器未正常結束；請查看該輪的執行狀態。")
                break
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()
            sample()


def run(args):
    manual = args.operator
    if manual and apps_running():
        raise RuntimeError("另一個 SpeakSlow 程序正在執行；請在人工驗收時先結束它。")
    apps = {"v2": Path("/Applications/SpeakSlow.app"), "v3": args.candidate.resolve()}
    hosts = {v: identify(app, v) for v, app in apps.items()}
    root = OUT / "v3-build"
    root.mkdir(parents=True, exist_ok=True)
    directory = Path(tempfile.mkdtemp(prefix="paired-receiver-", dir=root))
    manifest = directory / "manifest.json"
    plan = launch_order(args.pairs)
    report = dict(
        format=1,
        run_id=str(uuid.uuid4()),
        mode="operator" if manual else "launch_check",
        prompt_id=args.prompt,
        planned=plan,
        samples_per_launch=1 + args.warm_runs,
        os_build=checked(["sw_vers", "-buildVersion"], text=True).strip(),
        machine_model=checked(["sysctl", "-n", "hw.model"], text=True).strip(),
        apps={v: metadata for v, (_, metadata) in hosts.items()},
        launches=[],
        complete=False,
    )
    atomic_json(manifest, report)
    print(manifest, flush=True)
    receiver, driver = build_tools(directory)
    report["receiver_sha256"] = digest(receiver)
    report["assets_before"] = {v: probe(app) for v, app in apps.items()}
    atomic_json(manifest, report)
    for i, v in enumerate(plan):
        if manual and apps_running():
            raise RuntimeError("another SpeakSlow instance appeared")
        block = dict(version=v, launch_id=str(uuid.uuid4()), ordinal=i + 1, state="starting")
        report["launches"].append(block)
        atomic_json(manifest, report)
        if manual:
            print(f"第 {i + 1}/{len(plan)} 次啟動：{v}，首筆冷機，後續 {args.warm_runs} 筆暖機。", flush=True)
        profile = directory / f"launch-{i + 1:02}-{v}"
        db = profile / DB_NAMES[v]
        expected = seed(db, manual)
        host = Host(apps[v], hosts[v][0], profile, v)
        try:
            until(host.attached, "host did not open its isolated database")
            until(lambda: conditions_match(db, expected), "host did not apply the paired settings", 25)
            assert sql(db, "SELECT count(*) FROM transcriptions") == [(0,)]
            block.update(
                pid=host.pid,
                db_identity=db_identity(db),
                initial_rows=0,
                verified_at_start=True,
                verified_start_ns=time.monotonic_ns(),
                state="ready",
                hotkey_enabled=manual,
            )
            atomic_json(manifest, report)
            events = directory / (profile.name + ".jsonl")
            receiver_args = [
                db,
                events,
                v,
                str(1 + args.warm_runs),
                str(host.pid),
                host.exe,
                report["run_id"],
                block["launch_id"],
                args.prompt,
            ]
            inspect_start = time.monotonic_ns()
            binding = json.loads(
                checked([receiver, "--inspect-series", *receiver_args], cwd=ROOT, timeout=10)
            )
            if not inspect_start <= binding["observed_ns"] <= time.monotonic_ns():
                raise RuntimeError("runner and receiver monotonic clocks differ")
            if binding["host_pid"] != host.pid or (manual and not binding["sole_speakslow"]):
                raise RuntimeError("receiver could not verify the selected host")
            if manual and "unknown" in binding["system_input"].values():
                raise RuntimeError("無法核對系統預設麥克風與取樣率。")
            block["binding_probe"] = binding
            if manual:
                block["events"] = events.name
                atomic_json(manifest, report)
            samples = directory / (profile.name + ".resources.jsonl")
            block["resources"] = samples.name
            atomic_json(manifest, report)
            observe_receiver(receiver, receiver_args, host, samples, manual)
            block["resources_sha256"] = digest(samples)
            block["verified_at_end"] = host.attached() and db_identity(db) == block["db_identity"]
            block["verified_end_ns"] = time.monotonic_ns()
            block["settings_unchanged"] = conditions_match(db, expected)
            block["final_rows"] = sql(db, "SELECT count(*) FROM transcriptions")[0][0]
            if manual and events.is_file():
                block["events_sha256"] = digest(events)
            if not block["verified_at_end"] or not block["settings_unchanged"]:
                raise RuntimeError("host or profile binding changed during the series")
            if manual:
                outcomes, _, _ = validate_block(directory, report, block)
                if len(outcomes) != 1 + args.warm_runs or any(
                    r.get("outcome") != "matched" for _, r in outcomes
                ):
                    last = outcomes[-1][1].get("outcome", "incomplete") if outcomes else "no_start"
                    raise RuntimeError(f"{v} 量測未完成（{last}）；原始樣本已保留。")
            elif block["final_rows"] != 0:
                raise RuntimeError("unexpected history in launch check")
            block["state"] = "checked"
        except KeyboardInterrupt:
            block["state"] = "interrupted"
            raise
        except (OSError, RuntimeError, ValueError, subprocess.SubprocessError):
            block["state"] = "failed"
            raise
        finally:
            if block.get("events") and (directory / block["events"]).is_file():
                block["events_sha256"] = digest(directory / block["events"])
            try:
                block["normal_exit"] = host.quit(driver)
            finally:
                atomic_json(manifest, report)
        if not block["normal_exit"]:
            raise RuntimeError("owned host exited unexpectedly")
    if digest(receiver) != report["receiver_sha256"]:
        raise RuntimeError("receiver changed during the session")
    report["apps_after"] = {v: identify(app, v)[1] for v, app in apps.items()}
    if report["apps_after"] != report["apps"]:
        raise RuntimeError("tested app changed during the session")
    report["assets_after"] = {v: probe(app) for v, app in apps.items()}
    if report["assets_before"] != report["assets_after"]:
        raise RuntimeError("Apple asset availability changed")
    report["complete"] = True
    atomic_json(manifest, report)
    return manifest


def validate_block(root, manifest, block, *, sealed=True, allow_truncated=False):
    """Return starts and terminal outcomes, including an interrupted last trial."""
    path = (root / block["events"]).resolve()
    if path.parent != root.resolve():
        raise ValueError("report outside run directory")
    data = path.read_bytes()
    if sealed and hashlib.sha256(data).hexdigest() != block["events_sha256"]:
        raise ValueError("report digest mismatch")
    rows, truncated = receipts.decode_events(data, path, allow_truncated)
    list(receipts.summarize_rows([(path, rows)]))
    trials = []
    source = "logic_fixture" if manifest["mode"] == "logic_check" else "paired_receiver"
    last_id = 0
    for row in rows:
        n = row["sample"]
        if type(n) is not int or not 1 <= n <= manifest["samples_per_launch"]:
            raise ValueError("invalid host-local sample ordinal")
        case = block["version"] + ("-cold" if n == 1 else "-warm")
        if (
            row["source"],
            row["case"],
            row["run_id"],
            row["launch_id"],
            row["host_pid"],
            row["prompt_id"],
        ) != (source, case, manifest["run_id"], block["launch_id"], block["pid"], manifest["prompt_id"]):
            raise ValueError("event does not belong to this host, phase or prompt")
        if row["start_ns"] < block["verified_start_ns"] or (
            block.get("verified_end_ns") is not None
            and max(row["start_ns"], row.get("stop_observed_ns", 0), row.get("received_ns", 0))
            > block["verified_end_ns"]
        ):
            raise ValueError("event outside verified process lifetime")
        if row["event"] == "start":
            if n != len(trials) + 1 or (trials and trials[-1][1].get("outcome") != "matched"):
                raise ValueError("warm sample without a verified preceding receipt")
            if trials and row["start_ns"] <= trials[-1][1]["received_ns"]:
                raise ValueError("warm sample predates previous receipt")
            trials.append((row, {}))
        elif not trials or n != len(trials):
            raise ValueError("event from a different trial")
        if row["event"] == "stop":
            if not row["start_ns"] <= row["stop_ns"] <= row["stop_observed_ns"]:
                raise ValueError("inconsistent key-event clock")
        if row["event"] == "result":
            start = trials[-1][0]
            if row["outcome"] == "matched":
                if start["history_rows_before"] != n - 1 or start["max_id_before"] != last_id:
                    raise ValueError("unexpected history between host-local trials")
                if (
                    row["received_ns"] != row["last_field_edit_ns"]
                    or row["elapsed_ms"] > start["observation_window_seconds"] * 1000
                    or not isinstance(row.get("reference_errors"), int)
                    or row["reference_errors"] < 0
                    or row.get("reference_chars", 0) <= 0
                ):
                    raise ValueError("missing final-field, prompt or timing evidence")
                last_id = row["new_row_id"]
            trials[-1] = (start, row)
    return trials, rows, truncated


def load_resources(directory, block):
    path = (directory / block["resources"]).resolve()
    if path.parent != directory.resolve() or digest(path) != block["resources_sha256"]:
        raise ValueError("resource report path or digest mismatch")
    rows = []
    for line in path.read_text().splitlines():
        sample = json.loads(line)
        if rows and sample["at_ns"] <= rows[-1][0]:
            raise ValueError("out of order resource sample")
        owned = sample["owned"]
        ok = any(p["pid"] == block["pid"] for p in owned) and all(p["readable"] for p in owned)
        rows.append((sample["at_ns"], sum(p["footprint_bytes"] for p in owned) if ok else None))
    return rows


def summarize_manifest(path):
    from collections import Counter

    m = json.loads(path.read_bytes())
    mode = m["mode"]
    if mode not in ("operator", "launch_check", "logic_check") or m["format"] != 1:
        raise ValueError("unknown session type")
    plan = m["planned"]
    blocks = m["launches"]
    if not plan or len(plan) % 2 or plan != launch_order(len(plan) // 2) or len(blocks) > len(plan):
        raise ValueError("invalid paired order")
    if m["samples_per_launch"] < 2 or m["prompt_id"] not in ("mixed", "zh-TW"):
        raise ValueError("invalid series configuration")
    uuid.UUID(m["run_id"])
    ids = set()
    identities = set()
    paths = set()
    policy = None
    unsealed = 0
    truncated_reports = 0
    resource_runs = []
    all_verified = m["complete"] and len(blocks) == len(plan)
    expected_probe = dict(protocol=2, state="ready", locale="zh-TW", profile="accurate")
    if (
        m.get("assets_before") != {v: expected_probe for v in IDS}
        or m.get("assets_before") != m.get("assets_after")
        or m.get("apps_after") != m.get("apps")
        or not m.get("os_build")
        or not m.get("machine_model")
        or not m.get("receiver_sha256")
    ):
        all_verified = False
    if mode != "logic_check":
        for v in IDS:
            build = m.get("apps", {}).get(v, {})
            if (
                build.get("bundle_id") != IDS[v]
                or len(build.get("host_sha256", "")) != 64
                or len(build.get("helper_sha256", "")) != 64
                or (
                    v == "v2"
                    and (build.get("version") != "2.1.1" or build.get("asar_sha256") != idle.EXPECTED_ARCHIVE)
                )
            ):
                raise ValueError("incomplete build identity")
    stats = {
        case: {
            "outcomes": Counter(),
            "timings": [],
            "starts": 0,
            "stops": 0,
            "edits": 0,
            "chars": 0,
            "windows": [],
        }
        for case in receipts.CASES
    }
    for i, b in enumerate(blocks):
        if b["version"] != plan[i] or b["ordinal"] != i + 1 or b["launch_id"] in ids:
            raise ValueError("duplicate launch or broken paired order")
        uuid.UUID(b["launch_id"])
        ids.add(b["launch_id"])
        if b.get("db_identity"):
            inode = tuple(b["db_identity"])
            if inode in identities:
                raise ValueError("reused database across cold starts")
            identities.add(inode)
        ok = (
            b.get("state") == "checked"
            and b.get("normal_exit") is True
            and b.get("verified_at_start") is True
            and b.get("verified_at_end") is True
            and b.get("settings_unchanged") is True
            and b.get("initial_rows") == 0
            and len(b.get("db_identity", [])) == 2
            and 0 < b.get("verified_start_ns", 0) <= b.get("verified_end_ns", 0)
            and b.get("hotkey_enabled") == (mode != "launch_check")
        )
        if mode != "logic_check":
            probe_record = b.get("binding_probe", {})
            ok = (
                ok
                and all(
                    probe_record.get(k) == value
                    for k, value in {
                        "host_pid": b.get("pid"),
                        "db_name": DB_NAMES[b["version"]],
                        "run_id": m["run_id"],
                        "launch_id": b["launch_id"],
                        "initial_rows": 0,
                        "finished_launching": True,
                        "receiver_bundle": "com.speakslow.acceptance.receiver",
                    }.items()
                )
                and probe_record.get("receiver_pid", 0) > 0
                and probe_record["receiver_pid"] != b.get("pid")
            )
            if mode == "operator":
                ok = ok and probe_record.get("sole_speakslow") is True
        all_verified = all_verified and ok
        samples = []
        if b.get("resources_sha256"):
            samples = load_resources(path.parent, b)
            valid = [v for _, v in samples if v is not None]
            resource_runs.append(
                {
                    "launch_id": b["launch_id"],
                    "version": b["version"],
                    "samples": len(samples),
                    "incomplete": len(samples) - len(valid),
                    "initial_owned_bytes": samples[0][1] if samples else None,
                    "observed_peak_owned_bytes": max(valid, default=None),
                }
            )
        if mode == "launch_check":
            if b.get("events") or b.get("final_rows") != 0:
                all_verified = False
            continue
        if not b.get("events"):
            all_verified = False
            continue
        raw = (path.parent / b["events"]).resolve()
        if raw.parent != path.parent.resolve():
            raise ValueError("report outside run directory")
        sealed = bool(b.get("events_sha256"))
        if not sealed:
            unsealed += 1
            all_verified = False
            if not raw.is_file():
                continue
        if b["events"] in paths:
            raise ValueError("reused event report")
        paths.add(b["events"])
        allow_truncated = not sealed or (not m["complete"] and b.get("state") != "checked")
        trials, raw_rows, truncated = validate_block(
            path.parent, m, b, sealed=sealed, allow_truncated=allow_truncated
        )
        if truncated:
            all_verified = False
            truncated_reports += 1
        if len(trials) != m["samples_per_launch"] or b.get("final_rows") != len(trials):
            all_verified = False
        for start, result in trials:
            conditions = start["conditions"]
            if mode == "operator":
                mic = b.get("binding_probe", {}).get("system_input", {})
                if not mic or any(
                    conditions.get(k) != mic.get(k) or not mic.get(k) or mic[k] == "unknown"
                    for k in ("input_fingerprint", "input_nominal_hz")
                ):
                    all_verified = False
            if policy is None:
                policy = conditions
            if policy != conditions or (mode == "operator" and m["os_build"] not in conditions.get("os", "")):
                all_verified = False
            required = {
                "profile": "accurate",
                "language": "zh-TW",
                "convert": "true",
                "polish": "false",
                "provider": "off",
                "save_audio": "false",
                "paste": "true",
                "auto_enter": "false",
            }
            if any(conditions.get(k) != v for k, v in required.items()):
                all_verified = False
            st = stats[start["case"]]
            st["starts"] += 1
            outcome = result.get("outcome", "incomplete")
            st["outcomes"][outcome] += 1
            if outcome == "matched":
                st["timings"].append(result["elapsed_ms"])
                window = [v for t, v in samples if start["start_ns"] <= t <= result["received_ns"]]
                st["windows"].append(
                    {
                        "launch_id": b["launch_id"],
                        "sample": start["sample"],
                        "capture_key_span_ms": (result["stop_ns"] - start["start_ns"]) / 1e6,
                        "samples_in_window": len(window),
                        "incomplete": sum(v is None for v in window),
                        "sampled_peak_owned_bytes": max((v for v in window if v is not None), default=None),
                    }
                )
                st["edits"] += result["reference_errors"]
                st["chars"] += result["reference_chars"]
            else:
                all_verified = False
        # A stopped sample can be interrupted before its result is emitted.
        for row in raw_rows:
            if row["event"] == "stop":
                stats[row["case"]]["stops"] += 1
    cases = {}
    for case, s in stats.items():
        vals = sorted(s["timings"])
        eligible = mode == "operator" and all_verified
        planned = (
            0
            if mode == "launch_check"
            else plan.count(case[:2]) * (1 if case.endswith("-cold") else m["samples_per_launch"] - 1)
        )
        cases[case] = {
            "planned": planned,
            "not_started": planned - s["starts"],
            "started": s["starts"],
            "stopped": s["stops"],
            "matched": len(vals),
            "outcomes": dict(s["outcomes"]),
            "reference_errors": s["edits"],
            "reference_chars": s["chars"],
            "resource_windows": s["windows"],
            "p50_ms": receipts.quantile(vals, 0.5) if eligible else None,
            "p95_ms": receipts.quantile(vals, 0.95) if eligible else None,
        }
    deltas = {
        phase: {
            metric: (
                cases["v3-" + phase][metric] - cases["v2-" + phase][metric]
                if mode == "operator" and all_verified
                else None
            )
            for metric in ("p50_ms", "p95_ms")
        }
        for phase in ("cold", "warm")
    }
    return {
        "run_id": m["run_id"],
        "resource_runs": resource_runs,
        "all_launches_sampled": len(resource_runs) == len(plan)
        and all(r["samples"] > r["incomplete"] for r in resource_runs),
        "paired_deltas_v3_minus_v2": deltas,
        "mode": mode,
        "verified_plan": bool(all_verified),
        "launches": len(blocks),
        "latency_eligible": mode == "operator" and bool(all_verified),
        "unsealed_reports": unsealed,
        "truncated_reports": truncated_reports,
        "cases": cases,
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    action = parser.add_mutually_exclusive_group(required=True)
    action.add_argument(
        "--check",
        action="store_true",
        help="launch both hosts with recording shortcuts disabled; no spoken samples",
    )
    action.add_argument(
        "--operator", action="store_true", help="start attended microphone and external-field acceptance"
    )
    action.add_argument("--summarize", type=Path, metavar="MANIFEST")
    parser.add_argument("--candidate", type=Path)
    parser.add_argument("--pairs", type=int, default=2)
    parser.add_argument("--warm-runs", type=int, default=1)
    parser.add_argument("--prompt", choices=("zh-TW", "mixed"), default="mixed")
    args = parser.parse_args()
    if args.summarize:
        print(json.dumps(summarize_manifest(args.summarize.resolve()), indent=2))
        return
    if not args.candidate or args.pairs < 1 or args.warm_runs < 1:
        parser.error("a candidate, positive pair count and at least one warm trial are required")
    path = run(args)
    result = summarize_manifest(path)
    atomic_json(path.parent / "summary.json", result)
    if not result["verified_plan"]:
        raise RuntimeError("incomplete paired plan")


if __name__ == "__main__":
    try:
        main()
    except (OSError, RuntimeError, ValueError, subprocess.SubprocessError) as err:
        print(str(err), file=sys.stderr)
        sys.exit(1)
