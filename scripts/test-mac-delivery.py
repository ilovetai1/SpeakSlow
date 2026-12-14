"""Run private-pasteboard contracts and receiver-accounting fixtures on macOS."""
from pathlib import Path
import importlib.util
import json
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[1]
spec = importlib.util.spec_from_file_location("receipt_summary", ROOT / "scripts/summarize-receiver.py")
summary = importlib.util.module_from_spec(spec)
spec.loader.exec_module(summary)

def main():
    build = ROOT / "out/v3-build"
    build.mkdir(parents=True, exist_ok=True)
    work = Path(tempfile.mkdtemp(prefix="paste-receiver-", dir=build))
    probe, receiver = work / "pasteboard", work / "receiver"
    subprocess.run(["xcrun","clang","-fobjc-arc","-framework","Cocoa",
                    ROOT/"scripts/mac-pasteboard-probe.m",ROOT/"desktop/pasteboard_darwin.m",ROOT/"desktop/output_darwin.m",
                    "-o",probe],check=True)
    paste = json.loads(subprocess.check_output([probe],timeout=35))
    subprocess.run(["xcrun","swiftc","-O","-module-cache-path",build/"swift-cache",
                    ROOT/"scripts/mac-dictation-receiver.swift","-o",receiver],check=True)
    events = work / "logic-fixture.jsonl"
    logic = json.loads(subprocess.check_output([receiver,"--self-test",events]))
    groups = [g for g in summary.summarize([events]) if g["source"]=="logic_fixture"]
    assert sum(g["started"] for g in groups)==18 and sum(g["stopped"] for g in groups)==17
    assert sum(g["matched"] for g in groups)==3 and len(groups)==4
    assert sum(g["outcomes"].get("incomplete",0) for g in groups)==1
    assert all(g["p50_ms"] is None and g["p95_ms"] is None for g in groups)
    # Untagged v1 rows have no source discriminator. Keep the compatibility
    # fixture ephemeral so it cannot later be mistaken for a measured report.
    with tempfile.TemporaryDirectory() as tmp:
        legacy = Path(tmp) / "legacy-fixture.jsonl"
        legacy.write_text(json.dumps({"case":"v3-warm","matched_single_new_row":True,"elapsed_ms":1})+"\n")
        combined = list(summary.summarize([legacy,events]))
        assert len([g for g in combined if g["case"]=="v3-warm"])==5
        old = next(g for g in combined if g["format"]==1)
        assert old["started"] is None and old["matched"]==1
    try:
        list(summary.summarize([events,events]))
    except ValueError as e:
        assert "duplicate report" in str(e)
    else:
        raise AssertionError("duplicate input accepted")
    # The fixture times are invented clock ticks. They are deliberately excluded
    # from real latency percentiles and never promoted to manual receiver data.
    report={"pasteboard":paste,"receiver_logic":logic,"fixture_groups":groups,
            "legacy_separate":True,"duplicate_report_rejected":True,
            "hardware_recording_exercised":False,"global_paste_event_exercised":False}
    path=work/"results.json"
    path.write_text(json.dumps(report,indent=2)+"\n")
    print(path)

if __name__=="__main__":
    main()
