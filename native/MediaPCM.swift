// Local file decoder for dictation and time-aligned subtitles. Go passes the selected file
// as descriptor 3 and consumes bounded PCM16 blocks on stdout. No file name,
// transcript or framework diagnostic is logged.
import AVFoundation
import AudioToolbox
import Darwin
import Foundation
import UniformTypeIdentifiers

private enum DecodeIssue: Error { case format, timing, noAudio, tooLong }

// Keep the file's native rate for Speech's supported range. Other rates use
// a single Core Audio converter, drained once at EOF. Only codec output
// beyond the declared media interval is trimmed.
private final class MonoOutput {
  let converter: AVAudioConverter?
  let expected: Int64
  var written: Int64 = 0

  init(sourceRate: Int32, first: Int64, end: Int64) throws {
    let rate = min(96_000, max(8_000, sourceRate))
    func frame(_ value: Int64) -> Int64 {
      CMTimeConvertScale(
        CMTime(value: value, timescale: sourceRate), timescale: rate, method: .roundHalfAwayFromZero
      ).value
    }
    expected = frame(end) - frame(first)
    if sourceRate == rate {
      converter = nil
    } else {
      guard
        let src = AVAudioFormat(
          commonFormat: .pcmFormatInt16, sampleRate: Double(sourceRate), channels: 1,
          interleaved: true),
        let dst = AVAudioFormat(
          commonFormat: .pcmFormatInt16, sampleRate: Double(rate), channels: 1, interleaved: true),
        let c = AVAudioConverter(from: src, to: dst)
      else { throw DecodeIssue.format }
      converter = c
    }
    var header = Data("SSP1".utf8)
    var littleRate = UInt32(rate).littleEndian
    var origin = UInt64(frame(first)).littleEndian
    withUnsafeBytes(of: &littleRate) { header.append(contentsOf: $0) }
    withUnsafeBytes(of: &origin) { header.append(contentsOf: $0) }
    try FileHandle.standardOutput.write(contentsOf: header)
  }

  func push(_ bytes: UnsafeRawBufferPointer, frames: Int) throws {
    guard let address = bytes.baseAddress, bytes.count >= frames * 2 else {
      throw DecodeIssue.format
    }
    guard let converter else {
      try FileHandle.standardOutput.write(contentsOf: Data(bytes: address, count: frames * 2))
      written += Int64(frames)
      return
    }
    guard
      let input = AVAudioPCMBuffer(
        pcmFormat: converter.inputFormat, frameCapacity: AVAudioFrameCount(frames)),
      let target = input.int16ChannelData?[0]
    else { throw DecodeIssue.format }
    input.frameLength = AVAudioFrameCount(frames)
    memcpy(target, address, frames * 2)
    try convert(input)
  }
  private func convert(_ input: AVAudioPCMBuffer?) throws {
    guard let converter else { return }
    var supplied = false
    while true {
      guard let out = AVAudioPCMBuffer(pcmFormat: converter.outputFormat, frameCapacity: 8192)
      else {
        throw DecodeIssue.format
      }
      var error: NSError?
      let state = converter.convert(to: out, error: &error) { _, status in
        if !supplied, let input {
          supplied = true
          status.pointee = .haveData
          return input
        }
        status.pointee = input == nil ? .endOfStream : .noDataNow
        return nil
      }
      guard error == nil && state != .error else { throw DecodeIssue.format }
      let n = min(Int64(out.frameLength), expected - written)
      if n > 0 {
        guard let samples = out.int16ChannelData?[0] else { throw DecodeIssue.format }
        try FileHandle.standardOutput.write(contentsOf: Data(bytes: samples, count: Int(n) * 2))
        written += n
      }
      if state == .endOfStream || state == .inputRanDry { return }
      if out.frameLength == 0 { throw DecodeIssue.format }
    }
  }
  func finish() throws {
    try convert(nil)
    guard abs(written - expected) <= 1 else { throw DecodeIssue.timing }
  }
}

@main
struct MediaPCM {
  static func main() async {
    do {
      if CommandLine.arguments.dropFirst().elementsEqual(["--dictation-pcm", "v1"]) {
        try decodeDictation()
      } else {
        try await decode()
      }
    } catch DecodeIssue.timing { exit(5) } catch DecodeIssue.tooLong {
      exit(6)
    } catch DecodeIssue.noAudio { exit(4) } catch { exit(1) }
  }

  // Dictation and saved history share one 16 kHz mono PCM16 contract. Core
  // Audio owns decoding, downmixing and resampling; only one block is retained.
  private static func decodeDictation() throws {
    var opened: ExtAudioFileRef?
    guard ExtAudioFileOpenURL(URL(fileURLWithPath: "/dev/fd/3") as CFURL, &opened) == noErr,
      let file = opened else { throw DecodeIssue.format }
    defer { ExtAudioFileDispose(file) }
    var format = AudioStreamBasicDescription(
      mSampleRate: 16000, mFormatID: kAudioFormatLinearPCM,
      mFormatFlags: kAudioFormatFlagIsSignedInteger | kAudioFormatFlagIsPacked,
      mBytesPerPacket: 2, mFramesPerPacket: 1, mBytesPerFrame: 2, mChannelsPerFrame: 1,
      mBitsPerChannel: 16, mReserved: 0)
    guard ExtAudioFileSetProperty(file, kExtAudioFileProperty_ClientDataFormat,
      UInt32(MemoryLayout.size(ofValue: format)), &format) == noErr else { throw DecodeIssue.format }
    var source = AudioStreamBasicDescription()
    var size = UInt32(MemoryLayout.size(ofValue: source))
    guard ExtAudioFileGetProperty(file, kExtAudioFileProperty_FileDataFormat, &size, &source) == noErr
      else { throw DecodeIssue.format }
    if source.mSampleRate != format.mSampleRate {
      var converter: AudioConverterRef?
      size = UInt32(MemoryLayout.size(ofValue: converter))
      guard ExtAudioFileGetProperty(file, kExtAudioFileProperty_AudioConverter, &size, &converter) == noErr,
        let converter else { throw DecodeIssue.format }
      // Match the highest SRC quality used by the previous afconvert invocation.
      var quality = UInt32(kAudioConverterQuality_Max)
      var config: Unmanaged<CFArray>?
      guard AudioConverterSetProperty(converter, kAudioConverterSampleRateConverterQuality,
        UInt32(MemoryLayout.size(ofValue: quality)), &quality) == noErr,
        ExtAudioFileSetProperty(file, kExtAudioFileProperty_ConverterConfig,
          UInt32(MemoryLayout.size(ofValue: config)), &config) == noErr else { throw DecodeIssue.format }
    }
    try FileHandle.standardOutput.write(contentsOf: Data("PCM1".utf8))
    var totalFrames: UInt64 = 0
    var samples = [Int16](repeating: 0, count: 4096)
    try samples.withUnsafeMutableBytes { bytes in
      while true {
        var frames = UInt32(bytes.count / 2)
        var list = AudioBufferList(mNumberBuffers: 1, mBuffers: AudioBuffer(
          mNumberChannels: 1, mDataByteSize: UInt32(bytes.count), mData: bytes.baseAddress))
        guard ExtAudioFileRead(file, &frames, &list) == noErr,
          Int(frames) * 2 <= bytes.count,
          list.mBuffers.mDataByteSize == frames * 2 else { throw DecodeIssue.format }
        if frames == 0 { return }
        totalFrames += UInt64(frames)
        // A committed WAV uses a 32-bit RIFF length including its header.
        guard totalFrames <= (UInt64(UInt32.max) - 37) / 2 else { throw DecodeIssue.tooLong }
        try autoreleasepool {
          try FileHandle.standardOutput.write(contentsOf: Data(bytes: bytes.baseAddress!, count: Int(frames) * 2))
        }
      }
    }
  }

  private static func decode() async throws {
    var options: [String: Any] = [
      AVURLAssetPreferPreciseDurationAndTimingKey: true,
      AVURLAssetReferenceRestrictionsKey: AVAssetReferenceRestrictions.forbidAll.rawValue,
    ]
    guard let ext = CommandLine.arguments.dropFirst().first,
      let type = UTType(filenameExtension: ext),
      type.conforms(to: .audio) || type.conforms(to: .movie), let mime = type.preferredMIMEType
    else { throw DecodeIssue.format }
    options[AVURLAssetOverrideMIMETypeKey] = mime
    let asset = AVURLAsset(url: URL(fileURLWithPath: "/dev/fd/3"), options: options)
    guard let track = try await asset.loadTracks(withMediaType: .audio).first else {
      throw DecodeIssue.noAudio
    }
    let descriptions = try await track.load(.formatDescriptions)
    guard let format = descriptions.first,
      let source = CMAudioFormatDescriptionGetStreamBasicDescription(format)?.pointee,
      source.mSampleRate.isFinite, source.mSampleRate > 0
    else { throw DecodeIssue.format }
    // Keep native frames whenever the existing speech protocol supports the rate.
    // Apple Speech performs its own model-rate conversion and drains its converter.
    guard
      source.mSampleRate >= 1 && source.mSampleRate <= Double(Int32.max)
        && source.mSampleRate.rounded() == source.mSampleRate
    else {
      throw DecodeIssue.format
    }
    let rate = Int32(source.mSampleRate.rounded())
    let interval = try await track.load(.timeRange)
    // Track output may render empty edits as silent PCM starting at zero.
    // Only the container can distinguish those edits from recorded silence.
    let edits = try await track.load(.segments)
    let content = edits.filter { !$0.isEmpty }
    if !edits.isEmpty && content.isEmpty { throw DecodeIssue.noAudio }
    let lower = content.first?.timeMapping.target.start ?? interval.start
    let upper =
      content.last.map { CMTimeRangeGetEnd($0.timeMapping.target) } ?? CMTimeRangeGetEnd(interval)
    let mediaStart = CMTimeConvertScale(lower, timescale: rate, method: .roundHalfAwayFromZero)
    let trackEnd = CMTimeConvertScale(upper, timescale: rate, method: .roundHalfAwayFromZero)
    guard mediaStart.isNumeric, trackEnd.isNumeric, mediaStart.epoch == 0, trackEnd.epoch == 0,
      trackEnd.value > max(0, mediaStart.value)
    else { throw DecodeIssue.timing }
    let maxFrames = (Int64(UInt32.max) - 37) * Int64(rate) / 32_000
    guard trackEnd.value <= maxFrames, mediaStart.value >= -maxFrames else {
      throw DecodeIssue.tooLong
    }
    let firstFrame = max(0, mediaStart.value)
    let channels = Int(source.mChannelsPerFrame)
    guard channels > 0, channels <= 128 else { throw DecodeIssue.format }
    let reader = try AVAssetReader(asset: asset)
    reader.timeRange = CMTimeRange(start: CMTimeMaximum(.zero, lower), end: upper)
    let output = AVAssetReaderTrackOutput(
      track: track,
      outputSettings: [
        AVFormatIDKey: kAudioFormatLinearPCM,
        AVLinearPCMBitDepthKey: 16,
        AVLinearPCMIsFloatKey: false, AVLinearPCMIsBigEndianKey: false,
        AVLinearPCMIsNonInterleaved: false,
      ])
    guard reader.canAdd(output) else { throw DecodeIssue.format }
    let provider = reader.outputProvider(for: output)
    try reader.start()
    defer { reader.cancelReading() }

    var sink: MonoOutput?
    let silence = Data(count: 32_768)
    var written: Int64 = 0
    while let ready = try await provider.next() {
      try autoreleasepool {
        try ready.withUnsafeSampleBuffer { sample in
          guard let desc = CMSampleBufferGetFormatDescription(sample),
            let fmt = CMAudioFormatDescriptionGetStreamBasicDescription(desc)?.pointee,
            fmt.mFormatID == kAudioFormatLinearPCM, fmt.mSampleRate == Double(rate),
            Int(fmt.mChannelsPerFrame) == channels, Int(fmt.mBytesPerFrame) == channels * 2,
            fmt.mBitsPerChannel == 16,
            fmt.mFormatFlags & kAudioFormatFlagIsSignedInteger != 0,
            fmt.mFormatFlags & kAudioFormatFlagIsBigEndian == 0,
            let buffer = CMSampleBufferGetDataBuffer(sample)
          else { throw DecodeIssue.format }
          let pts = CMSampleBufferGetPresentationTimeStamp(sample)
          guard pts.isNumeric && pts.epoch == 0 else { throw DecodeIssue.timing }
          var start = CMTimeConvertScale(pts, timescale: rate, method: .roundHalfAwayFromZero)
            .value
          let frames = Int64(CMSampleBufferGetNumSamples(sample))
          guard frames > 0, frames <= maxFrames,
            CMBlockBufferGetDataLength(buffer) == Int(frames) * channels * 2,
            start >= -maxFrames, start <= maxFrames - frames
          else { throw DecodeIssue.tooLong }
          // Audio that starts after the video must keep its position in the
          // media timeline. Discard only decoder pre-roll before time zero.
          let skip = min(frames, max(0, firstFrame - start))
          let limit = min(frames, trackEnd.value - start)
          if skip >= limit { return }
          start += skip
          if sink == nil {
            written = start
            sink = try MonoOutput(sourceRate: rate, first: start, end: trackEnd.value)
          }
          guard let sink else { throw DecodeIssue.format }
          guard start >= written - 1 else { throw DecodeIssue.timing }
          while written < start {
            let n = min(start - written, Int64(silence.count / 2))
            try silence.withUnsafeBytes { try sink.push($0, frames: Int(n)) }
            written += n
          }
          var offset = Int(skip)
          while offset < Int(limit) {
            let count = min(16384 / channels, Int(limit) - offset)
            var input = [Int16](repeating: 0, count: count * channels)
            let status = input.withUnsafeMutableBytes { bytes in
              CMBlockBufferCopyDataBytes(
                buffer, atOffset: offset * channels * 2, dataLength: bytes.count,
                destination: bytes.baseAddress!)
            }
            guard status == kCMBlockBufferNoErr else { throw DecodeIssue.format }
            // Match the file workflow's equal-weight channel mix, including
            // opposite-polarity channels. Convert only the current packet.
            if channels > 1 {
              for frame in 0..<count {
                var sum = 0
                for channel in 0..<channels { sum += Int(input[frame * channels + channel]) }
                input[frame] = Int16(sum / channels)
              }
            }
            try input.withUnsafeBytes { bytes in
              try sink.push(bytes, frames: count)
            }
            offset += count
            written += Int64(count)
          }
        }
      }
    }
    guard reader.status == .completed, let sink else { throw DecodeIssue.noAudio }
    try sink.finish()
    guard abs(written - trackEnd.value) <= 1 else { throw DecodeIssue.timing }
  }
}
