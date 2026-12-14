// This owned helper keeps the system JavaScriptCore VM outside the Go runtime.
// The executable source is a fixed resource; transcripts are UTF-8 arguments.
import Foundation
import JavaScriptCore
import Darwin

private let limit = 32 * 1024 * 1024

private func readExactly(_ count: Int) throws -> Data {
    var data = Data()
    while data.count < count {
        guard let part = try FileHandle.standardInput.read(upToCount: count - data.count),
              !part.isEmpty else { break }
        data.append(part)
    }
    return data
}

@main private struct TextConvert {
    static func main() {
        let directory = URL(fileURLWithPath: CommandLine.arguments[0]).deletingLastPathComponent()
        do {
            guard let context = JSContext() else { exit(2) }
            let source = try String(contentsOf: directory.appendingPathComponent("opencc-cn2t.js"), encoding: .utf8)
            context.evaluateScript(source)
            guard context.exception == nil,
                  let factory = context.objectForKeyedSubscript("OpenCC"),
                  let convert = factory.invokeMethod("Converter", withArguments: [["from":"cn", "to":"tw"]]),
                  context.exception == nil, convert.isObject else { exit(2) }
            while true {
                let header = try readExactly(4)
                if header.isEmpty { return }
                guard header.count == 4 else { exit(2) }
                let size = header.reduce(0) { ($0 << 8) | Int($1) }
                guard size <= limit else { exit(2) }
                try autoreleasepool {
                    let data = try readExactly(size)
                    guard data.count == size, let input = String(data: data, encoding: .utf8),
                          let result = convert.call(withArguments: [input]),
                          context.exception == nil, result.isString,
                          let output = result.toString()?.data(using: .utf8), output.count <= limit else { exit(2) }
                    var length = UInt32(output.count).bigEndian
                    try FileHandle.standardOutput.write(contentsOf: withUnsafeBytes(of: &length) { Data($0) })
                    try FileHandle.standardOutput.write(contentsOf: output)
                }
            }
        } catch { exit(2) }
    }
}
