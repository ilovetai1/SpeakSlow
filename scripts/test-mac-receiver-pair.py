"""Test paired attribution with in-memory SQLite and the real local AppKit text view."""

import argparse
import copy
import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import uuid

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("paired", ROOT / "scripts/measure-mac-receiver.py")
paired = importlib.util.module_from_spec(spec)
spec.loader.exec_module(paired)


def run(receiver, work):
    root = work / "cases"
    meta = json.loads(subprocess.check_output([receiver, "--self-test-series", root], cwd=ROOT))
    path = root / "manifest.json"
    assets = {v: dict(protocol=2, state="ready", locale="zh-TW", profile="accurate") for v in paired.IDS}
    blocks = []
    for i, item in enumerate(meta["blocks"]):
        blocks.append(
            {
                **item,
                "db_identity": [0, i + 1],
                "state": "checked",
                "verified_at_start": True,
                "verified_at_end": True,
                "initial_rows": 0,
                "settings_unchanged": True,
                "final_rows": 2,
                "normal_exit": True,
                "hotkey_enabled": True,
                "events_sha256": paired.digest(root / item["events"]),
            }
        )
    m = dict(
        format=1,
        mode="logic_check",
        run_id=meta["run_id"],
        samples_per_launch=2,
        prompt_id="mixed",
        planned=["v2", "v3"],
        os_build="synthetic",
        machine_model="fixture",
        apps={},
        apps_after={},
        assets_before=assets,
        assets_after=assets,
        receiver_sha256=paired.digest(receiver),
        launches=blocks[:2],
        complete=True,
    )

    def summary(value):
        paired.atomic_json(path, value)
        return paired.summarize_manifest(path)

    def rejected(fn):
        try:
            fn()
        except ValueError:
            return
        raise AssertionError("invalid evidence accepted")

    base = summary(m)
    assert base["verified_plan"] and not base["latency_eligible"]
    assert all(
        s["started"] == s["stopped"] == s["matched"] == 1
        and s["reference_errors"] == 0
        and s["p50_ms"] is None
        and s["p95_ms"] is None
        for s in base["cases"].values()
    )
    assert all(v is None for d in base["paired_deltas_v3_minus_v2"].values() for v in d.values())
    for case in ("history_changed", "host_lost"):
        bad = copy.deepcopy(m)
        b = copy.deepcopy(next(b for b in blocks if b["scenario"] == case))
        b["ordinal"] = 2
        b["state"] = "aborted"
        bad["launches"][1] = b
        out = summary(bad)
        outcome = "unexpected_history" if case == "history_changed" else "host_exited"
        assert out["cases"]["v3-warm"]["outcomes"] == {outcome: 1} and not out["verified_plan"]
    for attr, value in [
        ("launch_id", str(uuid.uuid4())),
        ("pid", -1),
        ("ordinal", 1),
        ("events_sha256", "0" * 64),
        ("db_identity", blocks[0]["db_identity"]),
    ]:
        bad = copy.deepcopy(m)
        bad["launches"][1][attr] = value
        rejected(lambda: summary(bad))

    def changed_events(change):
        bad = copy.deepcopy(m)
        original = (root / blocks[1]["events"]).read_text().splitlines()
        rows = list(map(json.loads, original))
        change(rows)
        new = root / "changed.jsonl"
        new.write_text("".join(json.dumps(row) + "\n" for row in rows))
        bad["launches"][1].update(events=new.name, events_sha256=paired.digest(new))
        return bad

    for key, value in [
        ("case", "v3-cold"),
        ("run_id", str(uuid.uuid4())),
        ("source", "manual_receiver"),
        ("prompt_id", "zh-TW"),
        ("start_ns", 0),
    ]:
        rejected(lambda: summary(changed_events(lambda r: r[-1].update({key: value}))))
    rejected(lambda: summary(changed_events(lambda r: r[-2].update(stop_observed_ns=0))))
    rejected(lambda: summary(changed_events(lambda r: r[-1].update(reference_errors=-1))))
    # A crash before hashing the report must retain both the finished cold
    # trial and the partial warm one, without qualifying any percentile.
    partial = changed_events(lambda r: r.pop())
    partial["complete"] = False
    del partial["launches"][1]["events_sha256"]
    interrupted = summary(partial)
    assert interrupted["unsealed_reports"] == 1 and not interrupted["verified_plan"]
    assert interrupted["cases"]["v3-cold"]["matched"] == 1
    assert interrupted["cases"]["v3-warm"]["stopped"] == 1 and interrupted["cases"]["v3-warm"][
        "outcomes"
    ] == {"incomplete": 1}
    cut = root / partial["launches"][1]["events"]
    with cut.open("ab") as f:
        f.write(b'{"format":2,"event":"res')
    damaged = summary(partial)
    assert damaged["truncated_reports"] == 1 and damaged["cases"]["v3-warm"]["stopped"] == 1
    assert damaged["cases"]["v3-warm"]["outcomes"] == {"incomplete": 1}
    promoted = copy.deepcopy(m)
    promoted["mode"] = "operator"
    rejected(lambda: paired.validate_block(root, promoted, blocks[0]))
    drift = copy.deepcopy(m)
    drift["launches"][1]["settings_unchanged"] = False
    assert not summary(drift)["verified_plan"]
    assert not summary({**m, "assets_after": {}})["verified_plan"]
    generic = list(paired.receipts.summarize([root / blocks[0]["events"]]))
    assert all(g["p50_ms"] is None and g["p95_ms"] is None for g in generic)
    return {
        "synthetic": True,
        "real_field_delegate": True,
        "local_accessibility_setter": True,
        "private_pasteboard_reader": True,
        "delayed_history_kept_field_timestamp": meta["delayed_history_verified"],
        "cold_then_warm_same_instance": True,
        "foreign_history_and_exited_host_rejected": True,
        "wrong_launch_or_prompt_rejected": True,
        "unsealed_interruption_counted": True,
        "partial_last_line_preserved_prior_events": True,
        "synthetic_promotion_rejected": True,
        "logic_percentiles_suppressed": True,
    }


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--receiver", type=Path)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(dir=ROOT / "out/v3-build", prefix="series-test-") as d:
        work = Path(d)
        receiver = args.receiver.resolve() if args.receiver else paired.build_tools(work)[0]
        print(json.dumps(run(receiver, work), indent=2))
