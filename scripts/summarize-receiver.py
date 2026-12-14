"""Count every trial and summarize stop-to-verified-field times, by case and format."""
from collections import Counter, defaultdict
import json
import math
from pathlib import Path
import sys

CASES = ("v2-cold", "v3-cold", "v2-warm", "v3-warm")

def quantile(values, fraction):
    return values[math.ceil(len(values) * fraction) - 1] if values else None

def decode_events(data, path, allow_truncated=False):
    rows=[]
    for line in data.splitlines(keepends=True):
        try: rows.append(json.loads(line))
        except (UnicodeDecodeError, json.JSONDecodeError):
            if allow_truncated and not line.endswith(b"\n"):
                return rows, True
            raise ValueError(f"{path.name}:{len(rows)+1}: malformed receipt event") from None
    return rows, False

def summarize(paths):
    reports=((p,decode_events(p.read_bytes(),p)[0]) for p in map(Path,paths))
    yield from summarize_rows(reports)

def summarize_rows(reports):
    current = defaultdict(list)
    legacy = defaultdict(list)
    seen = set()
    for path,rows in reports:
        path = Path(path).resolve()
        if path in seen:
            raise ValueError("duplicate report path")
        seen.add(path)
        trials = {}
        for n, row in enumerate(rows, 1):
            case = row["case"]
            if case not in CASES:
                raise ValueError(f"{path.name}:{n}: unknown case")
            phase = row.get("event")
            if phase is None and row.get("format", 1) == 1:
                legacy[case].append(row)
                continue
            if row.get("format") != 2:
                raise ValueError(f"{path.name}:{n}: unknown format")
            source = row.get("source")
            if source not in ("manual_receiver","logic_fixture","paired_receiver"):
                raise ValueError(f"{path.name}:{n}: unknown measurement source")
            key = case, source, row["sample"]
            if phase == "start" and key not in trials:
                trials[key] = {"start": row}
                continue
            t = trials.get(key)
            if (t is None or phase not in ("stop", "result") or phase in t or
                    "result" in t or t["start"]["start_ns"] != row["start_ns"]):
                raise ValueError(f"{path.name}:{n}: invalid trial sequence")
            if phase == "stop" and row["stop_ns"] < row["start_ns"]:
                raise ValueError(f"{path.name}:{n}: invalid stop time")
            if phase == "result" and row.get("stop_ns") != t.get("stop", {}).get("stop_ns"):
                raise ValueError(f"{path.name}:{n}: inconsistent stop event")
            t[phase] = row
        for (case, source, _), trial in trials.items():
            context = {**trial["start"]["conditions"], "observation_window_seconds": trial["start"]["observation_window_seconds"]}
            if source == "paired_receiver":
                context.update(run_id=trial["start"]["run_id"], prompt_id=trial["start"]["prompt_id"])
            conditions = json.dumps(context, sort_keys=True)
            current[(case, source, conditions)].append(trial)

    for case in CASES:
        profiles = [k for k in current if k[0] == case]
        if not profiles and not legacy[case]:
            profiles = [(case, "manual_receiver", "{}")]
        for _, source, conditions in sorted(profiles):
            trials = current[(case, source, conditions)]
            outcomes = Counter()
            timings = []
            for t in trials:
                result = t.get("result", {})
                outcome = result.get("outcome", "incomplete")
                outcomes[outcome] += 1
                if outcome == "matched":
                    if ("stop" not in t or result.get("matched_single_new_row") is not True or
                            result.get("history_delta") != 1 or result.get("new_rows") != 1 or
                            result.get("new_row_id",0) <= t["start"].get("max_id_before",0) or
                            (case.startswith("v3") and result.get("new_row_receipts") != 1)):
                        raise ValueError("matched sample lacks single-row evidence")
                    elapsed = (result["received_ns"] - t["stop"]["stop_ns"]) / 1e6
                    if elapsed < 0 or not math.isclose(elapsed, result["elapsed_ms"], abs_tol=1e-6):
                        raise ValueError("invalid receipt timing")
                    policy = t["start"]["conditions"]
                    if "auto_enter" in policy:
                        expected = policy["auto_enter"] == "true" and policy.get("paste") == "true"
                        observed = result.get("first_return_ns")
                        if result.get("return_events") != int(expected) or expected != (observed is not None):
                            raise ValueError("invalid Return event count")
                        if expected and (observed < result["received_ns"] or
                                (observed-t["stop"]["stop_ns"])/1e9 > t["start"]["observation_window_seconds"]):
                            raise ValueError("Return outside the delivery window")
                    timings.append(elapsed)
            timings.sort()
            yield {"format": 2, "case": case, "source": source, "conditions": json.loads(conditions), "started": len(trials),
                       "stopped": sum("stop" in t for t in trials), "matched": len(timings),
                       "outcomes": dict(outcomes), "p50_ms": quantile(timings, .5) if source == "manual_receiver" else None,
                       "p95_ms": quantile(timings, .95) if source == "manual_receiver" else None}
        if legacy[case]:
            # Older reports contain terminal observations only and timed the
            # first field mutation. Do not pool them with complete-edit samples.
            rows = legacy[case]
            old = sorted(r["elapsed_ms"] for r in rows if r["matched_single_new_row"])
            yield {"format": 1, "case": case, "observed": len(rows), "started": None,
                   "matched": len(old), "p50_ms": quantile(old, .5), "p95_ms": quantile(old, .95)}

if __name__ == "__main__":
    for group in summarize(sys.argv[1:]):
        print(json.dumps(group))
