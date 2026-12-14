"""Local macOS release lint. Only publish after two fresh live receiver trials."""
import argparse
import importlib.util
import json
import os
from pathlib import Path
import plistlib
import re
import sqlite3
import subprocess
import sys
import tempfile
import time
import uuid

ROOT = Path(__file__).resolve().parents[1]
APP = Path('/Applications/SpeakSlow.app')
REPO = 'ilovetai1/SpeakSlow'
PANEL = 'SpeakSlow 3 · 語音輸入'
ORCA = os.environ.get('ORCA_CLI_COMMAND', 'orca')


def require(condition, reason):
    if not condition:
        raise RuntimeError(reason)


def panel_visible(pid):
    raw = subprocess.check_output([ORCA, 'computer', 'list-windows', '--app',
                                   f'pid:{pid}', '--json'], timeout=15)
    result = json.loads(raw)['result']
    require(result['app']['pid'] == pid and result['app']['isRunning'], '無法核對測試程序')
    panels = [w for w in result['windows'] if w['title'] == PANEL]
    require(len(panels) <= 1 and all(not w['isMinimized'] and not w['isOffscreen'] for w in panels),
            '面板重複、最小化或不在螢幕內')
    return bool(panels)


def validate(trials):
    require(len(trials) == 1, '應有一筆完整口述')
    start, end = trials[0]
    require(start['conditions'].get('profile') == 'dictation', '發版驗收必須使用 Apple 聽寫')
    require(start['source'] == 'paired_receiver' and start['conditions']['paste'] == 'true'
            and start['conditions']['auto_enter'] == 'false', '未啟用自動貼上或來源錯誤')
    require(end.get('outcome') == 'matched' and end['matched_single_new_row'] is True
            and end['end_reason'] == 'field_settled' and end['characters'] > 0
            and end['history_delta'] == end['new_rows'] == end['new_row_receipts'] == 1
            and end['return_events'] == 0 and end['received_ns'] >= end['stop_ns'],
            '欄位未收到唯一且正確的文字，或誤按 Enter')


def trial(pair, tools, work, visible):
    receiver, quit_driver = tools
    phase = 'open' if visible else 'closed'
    profile = work / phase
    db = profile / 'candidate.sqlite3'
    expected = pair.seed(db, True)
    expected['apple_response_profile'] = 'dictation'
    expected['show_controls_on_launch'] = visible
    with sqlite3.connect(db) as conn:
        for key in ('apple_response_profile', 'show_controls_on_launch'):
            conn.execute('INSERT OR REPLACE INTO settings(key,value) VALUES(?,?)',
                         (key, json.dumps(expected[key])))
    require(not pair.apps_running(), '請先結束其他 SpeakSlow 程序')
    host = pair.Host(APP, APP / 'Contents/MacOS/SpeakSlow', profile, 'v3')
    try:
        pair.until(host.attached, '測試資料庫未開啟')
        pair.until(lambda: pair.conditions_match(db, expected), '測試設定不符')
        meta = dict(mode='operator', run_id=str(uuid.uuid4()), samples_per_launch=1, prompt_id='zh-TW')
        events = work / (phase + '.jsonl')
        block = dict(version='v3', pid=host.pid, launch_id=str(uuid.uuid4()), events=events.name)
        args = [db, events, 'v3', '1', str(host.pid), host.exe, meta['run_id'], block['launch_id'], 'zh-TW']
        binding = json.loads(pair.checked([receiver, '--inspect-series', *args], cwd=ROOT, timeout=15))
        require(binding['sole_speakslow'] and binding['host_pid'] == host.pid, '無法確認唯一測試程序')
        if visible:
            pair.until(lambda: panel_visible(host.pid), '控制面板未顯示', 15)
        else:
            require(not panel_visible(host.pid), '控制面板應關閉')
        print(f'面板 {phase}。在驗收欄位按右 Option，念出提示句，再按右 Option。請勿手動輸入或貼上。', flush=True)
        block['verified_start_ns'] = time.monotonic_ns()
        subprocess.run([receiver, '--series', *args], cwd=ROOT, timeout=300, check=True)
        block['verified_end_ns'] = time.monotonic_ns()
        require(host.attached() and panel_visible(host.pid) == visible, '程序或面板狀態改變')
        require(pair.conditions_match(db, expected), '測試中設定改變')
        block['events_sha256'] = pair.digest(events)
        trials, _, _ = pair.validate_block(work, meta, block)
        validate(trials)
        print(f'PASS panel={phase}', flush=True)
    finally:
        require(host.quit(quit_driver), '測試程序異常退出')


def gate(check, publish):
    for visible in (False, True):
        check(visible)
    if publish:
        publish()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--publish', action='store_true', help='通過後發布已存在的 macos-X.Y.Z tag')
    parser.add_argument('notes', nargs='?', type=Path, help='版本說明檔，發布時必填')
    args = parser.parse_args()
    if args.publish != bool(args.notes):
        parser.error('發布時須同時提供 --publish 及版本說明檔')
    require(__debug__, '請勿使用 Python -O')
    require(sys.platform == 'darwin', '需要 macOS 實機')
    spec = importlib.util.spec_from_file_location('pair', ROOT / 'scripts/measure-mac-receiver.py')
    pair = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(pair)
    info = plistlib.loads((APP / 'Contents/Info.plist').read_bytes())
    version = info['CFBundleShortVersionString']
    require(info['CFBundleIdentifier'] == pair.IDS['v3'] and re.fullmatch(r'3\.\d+\.\d+', version),
            '需要已安裝的 SpeakSlow 3')
    require(not pair.apps_running(), '請先正常結束 SpeakSlow，再執行實機驗收')
    if args.publish:
        require(args.notes.is_file() and args.notes.read_text().strip(), '缺少版本說明')
    subprocess.run([ORCA, 'computer', 'permissions'], check=True)
    subprocess.run(['codesign', '--verify', '--deep', '--strict', APP], check=True)
    subprocess.run(['node', '--test', 'test/mac-install.test.js'], cwd=ROOT, check=True)
    for test in ('test-release-mac-v3.py', 'test-mac-delivery.py', 'test-mac-receiver-pair.py'):
        subprocess.run([sys.executable, ROOT / 'scripts' / test], check=True)
    root = ROOT / 'out/v3-build'
    with tempfile.TemporaryDirectory(dir=root) as tmp:
        work = Path(tmp)
        tools = pair.build_tools(work)
        archive = work / f'SpeakSlow-{version}-macOS-arm64.zip'
        subprocess.run(['ditto', '-c', '-k', '--keepParent', APP, archive], check=True)
        subprocess.run(['ditto', '-x', '-k', archive, work / 'check'], check=True)
        original = work / 'check' / APP.name
        digest = pair.digest(archive)

        def check(visible):
            subprocess.run(['diff', '-qr', original, APP], check=True)
            trial(pair, tools, work, visible)
            subprocess.run(['diff', '-qr', original, APP], check=True)

        def publish():
            require(pair.digest(archive) == digest, '安裝包已改變')
            sums = work / 'SHA256SUMS.txt'
            sums.write_text(f'{digest}  {archive.name}\n')
            subprocess.run(['gh', 'release', 'create', 'macos-' + version, archive, sums,
                            '--repo', REPO, '--verify-tag', '--title', 'SpeakSlow ' + version,
                            '--notes-file', args.notes], check=True)

        gate(check, publish if args.publish else None)
        print(f'PASS SpeakSlow {version} sha256={digest}')


if __name__ == '__main__':
    try:
        main()
    except (RuntimeError, OSError, subprocess.SubprocessError, ValueError) as error:
        sys.exit(f'發版驗收中止：{error}')
