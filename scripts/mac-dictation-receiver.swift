// Operator-controlled target. Only counts, event times and verification outcomes
// leave memory. The database is opened read-only inside the disposable out tree.
import AppKit
import CoreAudio
import CryptoKit
import Darwin
import SQLite3

private let labels = ["v2-cold", "v2-warm", "v3-cold", "v3-warm"]
private let transient = unsafeBitCast(-1, to: sqlite3_destructor_type.self)

struct HistoryState {
  let total: Int64
  let newest: Int64
}
struct HistoryCheck {
  let delta: Int64
  let newRows: Int64
  let newest: Int64
  let receipts: Int64?
  let textMatches: Bool
  var unique: Bool { delta == 1 && newRows == 1 && (receipts == nil || receipts == 1) }
}

// One newly launched dictation process owns a series. Only a verified cold
// receipt permits the next attempt to count as warm.
struct ReceiptSeries {
  let runID: String
  let launchID: String
  let version: String
  let limit: Int
  let promptID: String
  let pid: Int32
  let alive: () -> Bool

  var prompt: String {
    promptID == "mixed" ? "今天用 Go 測試中文和 Apple 語音辨識。" : "今天下午三點開會，請把會議記錄存到資料夾。"
  }
}
// Read device metadata only; this does not open an input stream. Salt the
// persistent Core Audio UID per run so reports do not expose device serials.
func inputConditions(runID: String) -> [String: String] {
  let unknown = ["input_fingerprint": "unknown", "input_nominal_hz": "unknown"]
  func address(_ selector: AudioObjectPropertySelector) -> AudioObjectPropertyAddress {
    AudioObjectPropertyAddress(
      mSelector: selector, mScope: kAudioObjectPropertyScopeGlobal,
      mElement: kAudioObjectPropertyElementMain)
  }
  var device = AudioObjectID(kAudioObjectUnknown)
  var len = UInt32(MemoryLayout.size(ofValue: device))
  var defaultInput = address(kAudioHardwarePropertyDefaultInputDevice)
  guard
    AudioObjectGetPropertyData(
      AudioObjectID(kAudioObjectSystemObject), &defaultInput, 0, nil, &len, &device) == noErr,
    device != kAudioObjectUnknown
  else { return unknown }
  var uid: Unmanaged<CFString>?
  var key = address(kAudioDevicePropertyDeviceUID)
  len = UInt32(MemoryLayout.size(ofValue: uid))
  guard AudioObjectGetPropertyData(device, &key, 0, nil, &len, &uid) == noErr, let uid else {
    return unknown
  }
  let value = uid.takeRetainedValue() as String
  var rate: Float64 = 0
  key = address(kAudioDevicePropertyNominalSampleRate)
  len = UInt32(MemoryLayout.size(ofValue: rate))
  guard !value.isEmpty, AudioObjectGetPropertyData(device, &key, 0, nil, &len, &rate) == noErr,
    rate.isFinite, rate > 0
  else { return unknown }
  let fingerprint = SHA256.hash(data: Data((runID + "\0" + value).utf8)).map {
    String(format: "%02x", $0)
  }.joined()
  return ["input_fingerprint": fingerprint, "input_nominal_hz": String(rate)]
}

func referenceScore(_ text: String, _ prompt: String) -> (errors: Int, length: Int) {
  func normalized(_ value: String) -> [Unicode.Scalar] {
    value.precomposedStringWithCompatibilityMapping.lowercased().unicodeScalars.filter {
      CharacterSet.alphanumerics.contains($0)
    }.map { $0 }
  }
  let reference = normalized(prompt)
  var row = Array(0...reference.count)
  for (i, c) in normalized(text).enumerated() {
    var next = [i + 1]
    for (j, target) in reference.enumerated() {
      next.append(min(next[j] + 1, row[j + 1] + 1, row[j] + (c == target ? 0 : 1)))
    }
    row = next
  }
  return (row[reference.count], reference.count)
}

final class Trials {
  struct Trial {
    let number: Int
    let began: UInt64
    let before: HistoryState?
    let conditions: [String: String]
    var stop: UInt64?
    var firstReturn: UInt64?
    var returnCount = 0
    var lastEdit: UInt64?
    var lastText = ""
    var matchedID: Int64?
  }
  let db: OpaquePointer
  let report: FileHandle
  private(set) var label: String
  let series: ReceiptSeries?
  private(set) var seriesFinished = false
  private var prior: HistoryState?
  let source: String
  let observationSeconds: Double
  private(set) var trial: Trial?
  private(set) var writeFailed = false
  private var number = 0

  init(
    _ db: OpaquePointer, _ report: FileHandle, _ label: String, _ seconds: Double,
    source: String = "manual_receiver", series: ReceiptSeries? = nil
  ) {
    self.db = db
    self.report = report
    self.label = label
    self.series = series
    self.source = source
    observationSeconds = seconds
  }

  private func conditions() -> [String: String] {
    var stmt: OpaquePointer?
    let keys =
      "SELECT key,value FROM settings WHERE key IN ('apple_response_profile','language','convert_transcription','enable_ai_optimization','ai_provider','apple_polishing_output_mode','ai_model','save_audio','paste_after_transcription','auto_enter_after_paste')"
    var values = [String: String]()
    guard sqlite3_prepare_v2(db, keys, -1, &stmt, nil) == SQLITE_OK else {
      return ["settings": "unreadable"]
    }
    defer { sqlite3_finalize(stmt) }
    while true {
      let step = sqlite3_step(stmt)
      if step == SQLITE_DONE { break }
      guard step == SQLITE_ROW, let k = sqlite3_column_text(stmt, 0),
        let v = sqlite3_column_text(stmt, 1)
      else { return ["settings": "unreadable"] }
      let raw = String(cString: v)
      let key = String(cString: k)
      if key == "auto_enter_after_paste" || key == "paste_after_transcription" {
        let literal = raw.trimmingCharacters(in: CharacterSet(charactersIn: " \t\r\n"))
        values[key] =
          (key == "auto_enter_after_paste" ? literal == "true" : literal != "false")
          ? "true" : "false"
      } else if let string =
        (try? JSONSerialization.jsonObject(with: Data(raw.utf8), options: .fragmentsAllowed))
        as? String
      {
        values[String(cString: k)] = string
      } else {
        values[String(cString: k)] = raw
      }
    }
    func setting(_ key: String, _ fallback: String, _ allowed: [String]) -> String {
      let value = values[key] ?? fallback
      return allowed.contains(value) ? value : "unknown"
    }
    let polish = setting("enable_ai_optimization", "false", ["true", "false"])
    let provider =
      polish == "true"
      ? setting(
        "ai_provider", "unknown",
        ["apple_on_device", "ollama", "openai", "deepseek", "gemini", "custom"]) : "off"
    // No user-defined endpoint, model name, device UID, transcript or API
    // key is included. Model/asset revisions still need a paired machine run.
    var result = [
      "os": ProcessInfo.processInfo.operatingSystemVersionString,
      "profile": setting(
        "apple_response_profile", "accurate", ["accurate", "responsive", "dictation"]),
      "language": setting("language", "zh-TW", ["zh-TW", "zh-CN", "en"]),
      "convert": setting("convert_transcription", "true", ["true", "false"]),
      "polish": polish, "provider": provider,
      "apple_output": provider == "apple_on_device"
        ? setting("apple_polishing_output_mode", "fast", ["fast", "wait_for_polished"]) : "n/a",
      "save_audio": setting("save_audio", "true", ["true", "false"]),
      "auto_enter": setting("auto_enter_after_paste", "false", ["true", "false"]),
      "paste": setting("paste_after_transcription", "true", ["true", "false"]),
    ]
    if let series, source == "paired_receiver" {
      result.merge(inputConditions(runID: series.runID)) { _, new in new }
    }
    if polish == "true" && provider != "apple_on_device" {
      if let model = values["ai_model"], !model.isEmpty {
        result["model_fingerprint"] = SHA256.hash(data: Data(model.utf8)).map {
          String(format: "%02x", $0)
        }.joined()
      } else {
        result["model_fingerprint"] = "unknown"
      }
    }
    return result
  }

  private func snapshot() -> HistoryState? {
    var stmt: OpaquePointer?
    guard
      sqlite3_prepare_v2(
        db, "SELECT count(*),coalesce(max(id),0) FROM transcriptions", -1, &stmt, nil) == SQLITE_OK
    else { return nil }
    defer { sqlite3_finalize(stmt) }
    guard sqlite3_step(stmt) == SQLITE_ROW else { return nil }
    return HistoryState(total: sqlite3_column_int64(stmt, 0), newest: sqlite3_column_int64(stmt, 1))
  }

  private func check(_ before: HistoryState, _ text: String) -> HistoryCheck? {
    // One SQLite statement supplies a consistent snapshot. A pre-existing
    // row with identical text cannot satisfy the new-row check.
    let receipt =
      label.hasPrefix("v3-")
      ? "(SELECT count(*) FROM recording_commits WHERE transcription_id=(SELECT max(id) FROM transcriptions WHERE id>?1))"
      : "NULL"
    let query = """
      SELECT (SELECT count(*) FROM transcriptions),count(*),coalesce(max(id),0),
             coalesce(max(CAST(coalesce(nullif(text,''),nullif(processed_text,''),raw_text,'') AS BLOB)=CAST(?2 AS BLOB)),0),
             \(receipt)
      FROM transcriptions WHERE id>?1
      """
    var stmt: OpaquePointer?
    guard sqlite3_prepare_v2(db, query, -1, &stmt, nil) == SQLITE_OK else { return nil }
    defer { sqlite3_finalize(stmt) }
    guard let size = Int32(exactly: text.utf8.count),
      sqlite3_bind_int64(stmt, 1, before.newest) == SQLITE_OK,
      text.withCString({ sqlite3_bind_text(stmt, 2, $0, size, transient) }) == SQLITE_OK,
      sqlite3_step(stmt) == SQLITE_ROW
    else { return nil }
    return HistoryCheck(
      delta: sqlite3_column_int64(stmt, 0) - before.total,
      newRows: sqlite3_column_int64(stmt, 1), newest: sqlite3_column_int64(stmt, 2),
      receipts: sqlite3_column_type(stmt, 4) == SQLITE_NULL ? nil : sqlite3_column_int64(stmt, 4),
      textMatches: sqlite3_column_int(stmt, 3) != 0)
  }

  private func emit(_ phase: String, _ t: Trial, _ fields: [String: Any] = [:]) {
    var row = fields
    row["source"] = source
    row["format"] = 2
    row["case"] = label
    if let series {
      row["run_id"] = series.runID
      row["launch_id"] = series.launchID
      row["host_pid"] = series.pid
      row["prompt_id"] = series.promptID
    }
    row["sample"] = t.number
    row["event"] = phase
    row["start_ns"] = t.began
    if let stop = t.stop { row["stop_ns"] = stop }
    do {
      var bytes = try JSONSerialization.data(withJSONObject: row)
      bytes.append(10)
      try report.write(contentsOf: bytes)
      try report.synchronize()
    } catch { writeFailed = true }
  }

  func begin(_ now: UInt64) {
    guard trial == nil && !writeFailed && !seriesFinished else { return }
    number += 1
    if let series { label = series.version + (number == 1 ? "-cold" : "-warm") }
    let t = Trial(number: number, began: now, before: snapshot(), conditions: conditions())
    trial = t
    var fields: [String: Any] = [
      "observation_window_seconds": observationSeconds, "conditions": t.conditions,
    ]
    if let before = t.before {
      fields["history_rows_before"] = before.total
      fields["max_id_before"] = before.newest
    }
    emit("start", t, fields)
    if t.before == nil {
      _ = end("database_unavailable", "")
    } else if let series {
      let expected = prior ?? HistoryState(total: 0, newest: 0)
      if !series.alive() {
        _ = end("host_exited", "")
      } else if t.before?.total != expected.total || t.before?.newest != expected.newest {
        _ = end("unexpected_history", "")
      }
    }
  }

  func stopped(_ now: UInt64, observed: UInt64? = nil) {
    guard var t = trial, t.stop == nil else { return }
    t.stop = now
    trial = t
    emit("stop", t, observed.map { ["stop_observed_ns": $0] } ?? [:])
  }

  func receivedReturn(_ now: UInt64) {
    guard var t = trial else { return }
    t.returnCount += 1
    if t.firstReturn == nil { t.firstReturn = now }
    trial = t
  }

  func changed(_ text: String, _ now: UInt64) {
    guard var t = trial, t.stop != nil, !text.utf8.elementsEqual(t.lastText.utf8) else { return }
    t.lastText = text
    t.lastEdit = now
    t.matchedID = nil
    // Fast mode may replace the stored baseline with a polished candidate
    // between delivery and the delayed DB check. Bind the observed baseline
    // to this particular new row while it is still available.
    if t.conditions["provider"] == "apple_on_device", t.conditions["apple_output"] == "fast",
      let before = t.before, let h = check(before, text), h.unique && h.textMatches
    {
      t.matchedID = h.newest
    }
    trial = t
  }

  func awaitingEvidence(_ text: String) -> Bool {
    guard let t = trial, let before = t.before, t.stop != nil, !text.isEmpty else { return false }
    guard let h = check(before, text) else { return true }
    if h.delta == 0 && h.newRows == 0 { return true }
    guard h.delta == 1 && h.newRows == 1 else { return false }
    if h.receipts == 0 || (!h.textMatches && t.matchedID != h.newest) { return true }
    return t.conditions["auto_enter"] == "true" && t.conditions["paste"] == "true"
      && t.returnCount == 0
  }

  @discardableResult func end(_ reason: String, _ text: String) -> String {
    guard let t = trial else { return "" }
    let h = t.before.flatMap { check($0, text) }
    var outcome: String
    if reason == "cancel" || reason == "close" || reason == "overlapping_trigger"
      || reason == "host_exited" || reason == "unexpected_history" || reason == "clock_unverified"
      || reason == "focus_lost"
    {
      outcome = reason
    } else if h == nil {
      outcome = "database_unavailable"
    } else if t.stop == nil {
      outcome = "missing_stop"
    } else if text.isEmpty {
      outcome = "no_receipt"
    } else if t.lastEdit == nil || !t.lastText.utf8.elementsEqual(text.utf8) {
      outcome = "unobserved_change"
    } else if h?.unique != true {
      outcome = "history_or_receipt_count_mismatch"
    } else if h?.textMatches != true && t.matchedID != h?.newest {
      outcome = "text_mismatch"
    } else {
      outcome = "matched"
    }
    if outcome == "matched", let edit = t.lastEdit, let stop = t.stop,
      edit < stop || Double(edit - stop) / 1e9 > observationSeconds
    {
      outcome = "outside_observation_window"
    }
    if outcome == "matched"
      && (t.conditions["settings"] == "unreadable" || t.conditions.values.contains("unknown")
        || t.conditions != conditions())
    {
      outcome = "conditions_unverified"
    }
    if outcome == "matched" {
      let expected = t.conditions["auto_enter"] == "true" && t.conditions["paste"] == "true"
      if t.returnCount != (expected ? 1 : 0) {
        outcome = "return_count_mismatch"
      } else if let sent = t.firstReturn, let edit = t.lastEdit,
        sent < edit
          || t.stop.map({ sent < $0 || Double(sent - $0) / 1e9 > observationSeconds }) == true
      {
        outcome = "return_out_of_order"
      }
    }
    if let series {
      if !series.alive() { outcome = "host_exited" }
      if outcome == "matched", let h, let before = t.before {
        prior = HistoryState(total: before.total + h.delta, newest: h.newest)
      }
      seriesFinished = outcome != "matched" || number >= series.limit
    }
    var fields: [String: Any] = [
      "return_events": t.returnCount,
      "outcome": outcome, "end_reason": reason, "characters": text.count,
      "matched_single_new_row": outcome == "matched",
    ]
    if let series, outcome == "matched" {
      let score = referenceScore(text, series.prompt)
      fields["reference_chars"] = score.length
      fields["reference_errors"] = score.errors
    }
    if let sent = t.firstReturn { fields["first_return_ns"] = sent }
    if let edited = t.lastEdit { fields["last_field_edit_ns"] = edited }
    if let h {
      fields["history_delta"] = h.delta
      fields["new_rows"] = h.newRows
      if h.newRows == 1 { fields["new_row_id"] = h.newest }
      if let receipts = h.receipts { fields["new_row_receipts"] = receipts }
    }
    if outcome == "matched", let received = t.lastEdit, let stop = t.stop {
      fields["received_ns"] = received
      fields["elapsed_ms"] = Double(received - stop) / 1e6
    }
    trial = nil
    emit("result", t, fields)
    return outcome
  }
}

final class Receiver: NSObject, NSApplicationDelegate, NSWindowDelegate, NSTextViewDelegate {
  let samples: Trials
  let window = NSWindow(
    contentRect: NSRect(x: 0, y: 0, width: 600, height: 280), styleMask: [.titled, .closable],
    backing: .buffered, defer: false)
  let field = NSTextView(frame: NSRect(x: 12, y: 12, width: 576, height: 184))
  let status = NSTextField(labelWithString: "聚焦欄位，按右 Option 開始或停止錄音。")
  private var monitor: Any?
  private var down = false
  private var hostWatch: Timer?
  private var deadline: Timer?
  private var verify: Timer?

  init(_ samples: Trials) { self.samples = samples }
  func applicationDidFinishLaunching(_ note: Notification) {
    window.title = "SpeakSlow 驗收接收欄位"
    window.delegate = self
    status.frame = NSRect(x: 12, y: 232, width: 576, height: 30)
    let end = NSButton(title: "結束這次樣本", target: self, action: #selector(endByOperator))
    end.frame = NSRect(x: 12, y: 199, width: 160, height: 28)
    for v in [status, end, field] as [NSView] { window.contentView?.addSubview(v) }
    if let series = samples.series {
      window.title += " · " + series.version
      let prompt = NSTextField(wrappingLabelWithString: "每次請朗讀「" + series.prompt + "」")
      prompt.frame = NSRect(x: 180, y: 194, width: 408, height: 38)
      window.contentView?.addSubview(prompt)
      hostWatch = Timer.scheduledTimer(withTimeInterval: 0.5, repeats: true) { [weak self] _ in
        guard let self, !series.alive() else { return }
        self.finish("host_exited")
        NSApp.terminate(nil)
      }
    }
    field.delegate = self
    field.isRichText = false
    window.center()
    window.makeKeyAndOrderFront(nil)
    window.makeFirstResponder(field)
    NSApp.activate()
    monitor = NSEvent.addLocalMonitorForEvents(matching: [.flagsChanged, .keyDown]) {
      [weak self] event in
      guard let self, self.window.isKeyWindow, event.window == nil || event.window === self.window
      else { return event }
      if event.type == .keyDown, event.keyCode == 36,
        event.modifierFlags.intersection([.command, .control, .shift, .option]).isEmpty,
        self.window.firstResponder === self.field, self.samples.trial != nil
      {
        self.samples.receivedReturn(DispatchTime.now().uptimeNanoseconds)
        return nil
      }
      if event.type == .keyDown && event.keyCode == 53 {
        self.finish("cancel")
        return event
      }
      guard event.type == .flagsChanged && event.keyCode == 61 else { return event }
      let pressed = (event.modifierFlags.rawValue & 0x40) != 0
      defer { self.down = pressed }
      guard pressed && !self.down && !self.samples.writeFailed else { return event }
      let observed = DispatchTime.now().uptimeNanoseconds
      // NSEvent timestamps and DispatchTime.uptimeNanoseconds are boot-relative.
      // Do not charge receiver run-loop scheduling delay to the app under test.
      let keyNS = event.timestamp * 1e9
      let usable =
        keyNS.isFinite && keyNS > 0 && keyNS <= Double(observed) && keyNS < Double(UInt64.max)
      let now = self.samples.series != nil && usable ? UInt64(keyNS) : observed
      if self.samples.series != nil && !usable {
        if self.samples.trial == nil { self.samples.begin(observed) }
        self.finish("clock_unverified")
        return event
      }
      if self.samples.trial == nil {
        guard self.window.firstResponder === self.field else {
          self.status.stringValue = "請先聚焦驗收欄位"
          return event
        }
        self.field.string = ""
        self.samples.begin(now)
        self.status.stringValue = self.samples.trial == nil ? "無法建立測量樣本" : "已觀察到開始鍵"
      } else if self.samples.trial?.stop == nil {
        self.samples.stopped(now, observed: self.samples.series == nil ? nil : observed)
        self.status.stringValue = "等待欄位收件"
        self.deadline = Timer.scheduledTimer(
          withTimeInterval: self.samples.observationSeconds, repeats: false
        ) { [weak self] _ in self?.finish("observation_window_elapsed") }
      } else {
        self.finish("overlapping_trigger")
      }
      self.checkWriter()
      return event
    }
  }
  func textDidChange(_ notification: Notification) {
    guard samples.trial?.stop != nil else { return }
    samples.changed(field.string, DispatchTime.now().uptimeNanoseconds)
    verify?.invalidate()
    guard !field.string.isEmpty else { return }
    verify = Timer.scheduledTimer(withTimeInterval: 1, repeats: false) { [weak self] _ in
      self?.settled()
    }
  }
  private func settled() {
    guard samples.trial != nil else { return }
    if samples.awaitingEvidence(field.string) {
      status.stringValue = "已觀察到欄位變更，等待核對歷史與收據"
      verify = Timer.scheduledTimer(withTimeInterval: 0.25, repeats: false) { [weak self] _ in
        self?.settled()
      }
    } else {
      finish("field_settled")
    }
  }
  @objc func endByOperator() {
    finish("operator_ended")
    window.makeFirstResponder(field)
  }
  func finish(_ reason: String) {
    deadline?.invalidate()
    verify?.invalidate()
    guard samples.trial != nil else { return }
    let outcome = samples.end(reason, field.string)
    status.stringValue = outcome == "matched" ? "已驗證欄位文字與唯一新增歷史" : "已記錄未通過樣本 · \(outcome)"
    checkWriter()
  }
  func checkWriter() {
    if samples.writeFailed { status.stringValue = "測量檔寫入失敗，請另開新報告" }
    if samples.source == "paired_receiver" && (samples.seriesFinished || samples.writeFailed) {
      DispatchQueue.main.async { NSApp.terminate(nil) }
    } else if let series = samples.series, samples.trial == nil {
      status.stringValue = "本次已核對，請在相同欄位進行下一次暖機口述（共 " + String(series.limit) + " 次）。"
    }
  }
  func windowDidResignKey(_ notification: Notification) {
    down = false
    finish("focus_lost")
  }
  func windowWillClose(_ notification: Notification) { finish("close") }
  func applicationWillTerminate(_ notification: Notification) {
    hostWatch?.invalidate()
    finish("close")
    if let monitor { NSEvent.removeMonitor(monitor) }
  }
  func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { true }
}

func selfTest() throws {
  var db: OpaquePointer?
  precondition(sqlite3_open(":memory:", &db) == SQLITE_OK)
  defer { sqlite3_close(db) }
  func exec(_ sql: String) { precondition(sqlite3_exec(db, sql, nil, nil, nil) == SQLITE_OK) }
  exec(
    "CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT); CREATE TABLE transcriptions(id INTEGER PRIMARY KEY,text TEXT,raw_text TEXT,processed_text TEXT); CREATE TABLE recording_commits(job_id TEXT PRIMARY KEY,transcription_id INTEGER)"
  )
  let url = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
  FileManager.default.createFile(
    atPath: url.path, contents: nil, attributes: [.posixPermissions: 0o600])
  defer { try? FileManager.default.removeItem(at: url) }
  let f = try FileHandle(forWritingTo: url)
  defer { try? f.close() }
  let log = Trials(db!, f, "v3-warm", 210, source: "logic_fixture")
  func start() {
    log.begin(100)
    log.stopped(200)
  }
  start()
  log.changed("A", 300)
  exec(
    "INSERT INTO transcriptions VALUES(1,'ABC','raw',NULL);INSERT INTO recording_commits VALUES('a',1)"
  )
  log.changed("ABC", 500)
  precondition(log.end("field_settled", "ABC") == "matched")
  start()
  exec("INSERT INTO transcriptions VALUES(2,'B','raw',NULL)")
  log.changed("B", 400)
  precondition(log.end("field_settled", "B") == "history_or_receipt_count_mismatch")
  start()
  exec(
    "INSERT INTO transcriptions VALUES(3,'polished','raw',NULL);INSERT INTO recording_commits VALUES('b',3)"
  )
  log.changed("raw", 400)
  precondition(log.end("field_settled", "raw") == "text_mismatch")
  exec(
    "INSERT INTO settings VALUES('enable_ai_optimization','true'),('ai_provider','apple_on_device')"
  )
  start()
  exec(
    "INSERT INTO transcriptions VALUES(4,'baseline','raw',NULL);INSERT INTO recording_commits VALUES('c',4)"
  )
  log.changed("baseline", 400)
  exec("UPDATE transcriptions SET text='candidate' WHERE id=4")
  precondition(log.end("field_settled", "baseline") == "matched")
  exec("DELETE FROM settings")
  start()
  precondition(log.end("observation_window_elapsed", "") == "no_receipt")
  log.begin(100)
  precondition(log.end("cancel", "") == "cancel")
  start()
  exec("INSERT INTO transcriptions VALUES(5,'same','raw',NULL),(6,'same','raw',NULL)")
  log.changed("same", 400)
  precondition(log.end("field_settled", "same") == "history_or_receipt_count_mismatch")
  start()
  precondition(log.end("close", "") == "close")
  start()
  exec(
    "INSERT INTO transcriptions VALUES(7,'same','raw',NULL);INSERT INTO recording_commits VALUES('d',7),('e',7)"
  )
  log.changed("same", 400)
  precondition(log.end("field_settled", "same") == "history_or_receipt_count_mismatch")
  start()
  exec(
    "INSERT INTO transcriptions VALUES(8,'updated condition','raw',NULL); INSERT INTO recording_commits VALUES('f',8)"
  )
  log.changed("updated condition", 400)
  exec("INSERT INTO settings VALUES('save_audio','false')")
  precondition(log.end("field_settled", "updated condition") == "conditions_unverified")
  start()
  exec(
    "INSERT INTO transcriptions VALUES(9,'stale','raw',NULL); INSERT INTO recording_commits VALUES('g',9)"
  )
  log.changed("stale", 400)
  exec("UPDATE transcriptions SET text='new' WHERE id=9")
  precondition(log.end("field_settled", "stale") == "text_mismatch")
  start()
  exec(
    "INSERT INTO transcriptions VALUES(10,'late','raw',NULL); INSERT INTO recording_commits VALUES('h',10)"
  )
  log.changed("late", 211_000_000_200)
  precondition(log.end("field_settled", "late") == "outside_observation_window")
  exec("INSERT INTO settings(key,value) VALUES('auto_enter_after_paste','true')")
  func returnSample(_ id: Int, _ events: [UInt64], _ expected: String) {
    start()
    exec(
      "INSERT INTO transcriptions VALUES(\(id),'input','raw',NULL);INSERT INTO recording_commits VALUES('return-\(id)',\(id))"
    )
    log.changed("input", 400)
    for event in events { log.receivedReturn(event) }
    precondition(log.end("field_settled", "input") == expected)
  }
  returnSample(20, [500], "matched")
  returnSample(21, [], "return_count_mismatch")
  returnSample(22, [500, 550], "return_count_mismatch")
  returnSample(23, [300], "return_out_of_order")
  exec("DELETE FROM settings WHERE key='auto_enter_after_paste'")
  returnSample(24, [500], "return_count_mismatch")
  start()  // Simulated interruption before a result was recorded.
  let rows = try String(contentsOf: url, encoding: .utf8).split(separator: "\n").map {
    try JSONSerialization.jsonObject(with: Data($0.utf8)) as! [String: Any]
  }
  let results = rows.filter { $0["event"] as? String == "result" }
  precondition(
    results.count == 17 && results.first?["received_ns"] as? Int == 500 && !log.writeFailed)
  if CommandLine.arguments.count == 3 {
    let destination = URL(fileURLWithPath: CommandLine.arguments[2])
    try FileManager.default.copyItem(at: url, to: destination)
  }
  print(
    "{\"logic_fixtures\":18,\"last_complete_edit_verified\":true,\"unique_receipt_verified\":true}")
}

// Exercise the real NSTextView delegate and verification timer inside this
// test process. The window stays hidden and uses a private pasteboard only.
func selfTestSeries(_ output: URL) throws {
  let runID = UUID().uuidString
  var blocks = [[String: Any]]()
  for (ordinal, scenario) in ["v2", "v3", "history_changed", "host_lost"].enumerated() {
    var handle: OpaquePointer?
    precondition(sqlite3_open(":memory:", &handle) == SQLITE_OK)
    let db = handle!
    defer { sqlite3_close(db) }
    func sql(_ q: String) { precondition(sqlite3_exec(db, q, nil, nil, nil) == SQLITE_OK) }
    sql(
      "CREATE TABLE settings(key TEXT PRIMARY KEY,value TEXT);INSERT INTO settings VALUES('save_audio','false');CREATE TABLE transcriptions(id INTEGER PRIMARY KEY,text TEXT,raw_text TEXT,processed_text TEXT);CREATE TABLE recording_commits(job_id TEXT,transcription_id INTEGER)"
    )
    var alive = true
    let series = ReceiptSeries(
      runID: runID, launchID: UUID().uuidString, version: scenario == "v2" ? "v2" : "v3", limit: 2,
      promptID: "mixed", pid: getpid(), alive: { alive })
    let file = output.appendingPathComponent(scenario + ".jsonl")
    guard
      FileManager.default.createFile(
        atPath: file.path, contents: nil, attributes: [.posixPermissions: 0o600])
    else { exit(2) }
    let events = try FileHandle(forWritingTo: file)
    let trials = Trials(
      db, events, series.version + "-cold", 210, source: "logic_fixture", series: series)
    _ = NSApplication.shared
    let receiver = Receiver(trials)
    receiver.window.isReleasedWhenClosed = false
    receiver.window.contentView?.addSubview(receiver.field)
    receiver.field.isRichText = false
    receiver.field.delegate = receiver
    receiver.window.makeFirstResponder(receiver.field)
    func now() -> UInt64 { DispatchTime.now().uptimeNanoseconds }
    func save(_ id: Int) {
      sql(
        "INSERT INTO transcriptions VALUES(\(id),'\(series.prompt)','raw',NULL);INSERT INTO recording_commits VALUES('test-\(id)',\(id))"
      )
    }
    let started = now()
    trials.begin(now())
    trials.stopped(now(), observed: now())
    receiver.field.setAccessibilitySelectedText(series.prompt)
    guard let firstEdit = trials.trial?.lastEdit, firstEdit >= started else {
      fatalError("field mutation was not observed")
    }
    precondition(trials.awaitingEvidence(receiver.field.string))
    var inserted: UInt64 = 0
    Timer.scheduledTimer(withTimeInterval: 1.15, repeats: false) { _ in
      save(1)
      inserted = now()
    }
    let until = Date(timeIntervalSinceNow: 4)
    while trials.trial != nil && Date() < until {
      _ = RunLoop.main.run(mode: .default, before: Date(timeIntervalSinceNow: 0.05))
    }
    precondition(trials.trial == nil && !trials.seriesFinished && firstEdit < inserted)
    if scenario == "history_changed" { save(2) }
    receiver.field.string = ""
    trials.begin(now())
    if scenario == "history_changed" {
      precondition(trials.seriesFinished && trials.trial == nil)
    } else {
      trials.stopped(now(), observed: now())
      save(2)
      let board = NSPasteboard.withUniqueName()
      board.setString(series.prompt, forType: .string)
      precondition(receiver.field.readSelection(from: board, type: .string))
      board.releaseGlobally()
      precondition(trials.trial?.lastEdit != nil && receiver.field.string == series.prompt)
      if scenario == "host_lost" { alive = false }
      receiver.finish("field_settled")
      precondition(trials.seriesFinished)
    }
    try events.close()
    let rows = try String(contentsOf: file, encoding: .utf8).split(separator: "\n").map {
      try JSONSerialization.jsonObject(with: Data($0.utf8)) as! [String: Any]
    }
    let results = rows.filter { $0["event"] as? String == "result" }
    precondition(
      results.count == 2 && (results[0]["received_ns"] as? NSNumber)?.uint64Value == firstEdit)
    let last = results[1]["outcome"] as? String
    precondition(
      last
        == (scenario == "history_changed"
          ? "unexpected_history" : scenario == "host_lost" ? "host_exited" : "matched"))
    trials.begin(now())
    precondition(trials.trial == nil)
    blocks.append([
      "scenario": scenario, "launch_id": series.launchID, "pid": series.pid,
      "version": series.version,
      "events": file.lastPathComponent, "verified_start_ns": started, "verified_end_ns": now(),
      "ordinal": ordinal + 1,
    ])
  }
  let result = try JSONSerialization.data(withJSONObject: [
    "run_id": runID, "blocks": blocks, "delayed_history_verified": true,
    "ax_setter_and_private_paste_observed": true,
  ])
  FileHandle.standardOutput.write(result)
}

let args = CommandLine.arguments
if args.count == 3 && args[1] == "--self-test-series" {
  let dest = URL(fileURLWithPath: args[2]).resolvingSymlinksInPath()
  guard mkdir(dest.path, 0o700) == 0 else { exit(2) }
  try selfTestSeries(dest)
  exit(0)
}
if (args.count == 2 || args.count == 3) && args[1] == "--self-test" {
  try selfTest()
  exit(0)
}
var series: ReceiptSeries?
let dbArgument: String
let reportArgument: String
let caseLabel: String
let seconds: Double
if args.count == 11, ["--series", "--inspect-series"].contains(args[1]) {
  guard ["v2", "v3"].contains(args[4]), let limit = Int(args[5]), limit > 0,
    let pid = Int32(args[6]), let host = NSRunningApplication(processIdentifier: pid),
    !host.isTerminated,
    host.bundleIdentifier == (args[4] == "v2" ? "com.speakslow.app" : "com.speakslow.v3.candidate"),
    Bundle.main.bundleIdentifier == "com.speakslow.acceptance.receiver",
    let exe = host.executableURL,
    exe.resolvingSymlinksInPath().path == args[7],
    UUID(uuidString: args[8]) != nil, UUID(uuidString: args[9]) != nil,
    ["zh-TW", "mixed"].contains(args[10])
  else { exit(2) }
  let launchDeadline = Date(timeIntervalSinceNow: 5)
  while !host.isFinishedLaunching && !host.isTerminated && Date() < launchDeadline {
    _ = RunLoop.current.run(mode: .default, before: Date(timeIntervalSinceNow: 0.05))
  }
  guard host.isFinishedLaunching && !host.isTerminated else { exit(2) }
  series = ReceiptSeries(
    runID: args[8], launchID: args[9], version: args[4], limit: limit, promptID: args[10], pid: pid,
    alive: {
      !host.isTerminated
        && !NSWorkspace.shared.runningApplications.contains {
          $0.processIdentifier != pid
            && ["com.speakslow.app", "com.speakslow.v3.candidate"].contains(
              $0.bundleIdentifier ?? "")
        }
    })
  dbArgument = args[2]
  reportArgument = args[3]
  caseLabel = args[4] + "-cold"
  seconds = 210
} else if (args.count == 4 || args.count == 5) && labels.contains(args[3]) {
  dbArgument = args[1]
  reportArgument = args[2]
  caseLabel = args[3]
  seconds = args.count == 5 ? Double(args[4]) ?? 0 : 210
} else {
  fputs(
    "usage: receiver OUT_TEST_DB NEW_REPORT_JSONL v2-cold|v2-warm|v3-cold|v3-warm [observation_seconds]\n",
    stderr)
  exit(2)
}
guard seconds.isFinite && seconds > 0 && seconds <= Double(Int32.max) else { exit(2) }
let out = URL(fileURLWithPath: FileManager.default.currentDirectoryPath).appendingPathComponent(
  "out"
).resolvingSymlinksInPath()
let dbFile = URL(fileURLWithPath: dbArgument).resolvingSymlinksInPath()
let reportFile = URL(fileURLWithPath: reportArgument).resolvingSymlinksInPath()
guard dbFile.path.hasPrefix(out.path + "/"), reportFile.path.hasPrefix(out.path + "/"),
  reportFile.pathExtension == "jsonl"
else { exit(2) }
var database: OpaquePointer?
guard sqlite3_open_v2(dbFile.path, &database, SQLITE_OPEN_READONLY, nil) == SQLITE_OK, let database
else { exit(2) }
if let series {
  guard
    dbFile.lastPathComponent == (series.version == "v2" ? "transcriptions.db" : "candidate.sqlite3")
  else { exit(2) }
  if args[1] == "--inspect-series" {
    var stmt: OpaquePointer?
    guard
      sqlite3_prepare_v2(database, "SELECT count(*) FROM transcriptions", -1, &stmt, nil)
        == SQLITE_OK,
      sqlite3_step(stmt) == SQLITE_ROW, sqlite3_column_int64(stmt, 0) == 0
    else { exit(2) }
    sqlite3_finalize(stmt)
    sqlite3_close(database)
    let proof = try JSONSerialization.data(withJSONObject: [
      "receiver_pid": getpid(), "host_pid": series.pid,
      "observed_ns": DispatchTime.now().uptimeNanoseconds,
      "receiver_bundle": Bundle.main.bundleIdentifier!, "initial_rows": 0,
      "db_name": dbFile.lastPathComponent, "finished_launching": true,
      "system_input": inputConditions(runID: series.runID),
      "run_id": series.runID, "launch_id": series.launchID, "sole_speakslow": series.alive(),
    ])
    FileHandle.standardOutput.write(proof)
    exit(0)
  }
  guard series.alive() else { exit(2) }
}
let fd = open(reportFile.path, O_WRONLY | O_CREAT | O_EXCL, 0o600)
guard fd >= 0 else { exit(2) }
let app = NSApplication.shared
let receiver = Receiver(
  Trials(
    database, FileHandle(fileDescriptor: fd, closeOnDealloc: true), caseLabel, seconds,
    source: series == nil ? "manual_receiver" : "paired_receiver", series: series))
app.delegate = receiver
app.setActivationPolicy(.regular)
app.run()
