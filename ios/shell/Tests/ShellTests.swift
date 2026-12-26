import Foundation
import CryptoKit
import Darwin

// Standalone unit test suite for the pure-Swift protocol, buffer validation,
// editable text mirror, Keychain AES-GCM envelope, key mapping, and URL filter.
// Run on macOS with:
//   swiftc -o shell_tests ios/shell/Sources/Wire.swift \
//     ios/shell/Sources/TextState.swift ios/shell/Sources/KeychainVault.swift \
//     ios/shell/Sources/KeyMap.swift ios/shell/Sources/Presenter.swift \
//     ios/shell/Tests/ShellTests.swift && ./shell_tests

var passed = 0
var failed = 0

func check(_ cond: Bool, _ msg: String, file: String = #file, line: Int = #line) {
    if cond {
        passed += 1
    } else {
        failed += 1
        fputs("FAIL \(file):\(line): \(msg)\n", stderr)
    }
}

func checkThrows<T>(_ expr: () throws -> T, _ msg: String, file: String = #file, line: Int = #line) {
    do {
        _ = try expr()
        failed += 1
        fputs("FAIL \(file):\(line): expected throw: \(msg)\n", stderr)
    } catch {
        passed += 1
    }
}

@main
struct ShellTestMain {
    static func main() {
        do {
            try runAllTests()
        } catch {
            failed += 1
            fputs("FAIL: uncaught error: \(error)\n", stderr)
        }
        print("ShellTests: \(passed) passed, \(failed) failed")
        exit(failed == 0 ? 0 : 1)
    }
}

func runAllTests() throws {
// 1. WireEnc / WireDec round-trip & bounds
do {
    let enc = WireEnc()
    enc.u32(0x12345678).i32(-42).u64(0x0102030405060708).f32(3.5).str("hello 🌍")
    var dec = WireDec(enc.done())
    check((try? dec.u32()) == 0x12345678, "u32 round-trip")
    check((try? dec.i32()) == -42, "i32 round-trip")
    check((try? dec.u64()) == 0x0102030405060708, "u64 round-trip")
    check((try? dec.f32()) == 3.5, "f32 round-trip")
    check((try? dec.str(max: 64)) == "hello 🌍", "utf8 string round-trip")
    checkThrows({ try dec.u32() }, "truncated u32")

    // NaN / Inf clamped to 0
    let nanEnc = WireEnc()
    nanEnc.f32(.nan).f32(.infinity)
    var nanDec = WireDec(nanEnc.done())
    check((try? nanDec.f32()) == 0, "NaN maps to 0")
    check((try? nanDec.f32()) == 0, "Inf maps to 0")
}

// 2. WireFramer chunking, multi-message, and error bounds
do {
    let framer = WireFramer()
    let p1 = WireEnc(); p1.u32(99)
    let p2 = WireEnc(); p2.str("ombrine")
    var stream = Data()
    stream.append(Wire.header(type: Wire.gHello, nfds: 0, length: p1.done().count))
    stream.append(p1.done())
    stream.append(Wire.header(type: Wire.gTitle, nfds: 0, length: p2.done().count))
    stream.append(p2.done())

    // Feed 3 bytes at a time
    var got: [WireMsg] = []
    var idx = 0
    while idx < stream.count {
        let end = min(stream.count, idx + 3)
        try framer.feed(bytes: stream[idx..<end])
        while let m = try framer.next() {
            got.append(m)
        }
        idx = end
    }
    check(got.count == 2, "chunked framer emits 2 messages")
    check(got[0].type == Wire.gHello && got[1].type == Wire.gTitle, "framer types match")

    // Reject oversized length
    let badFramer = WireFramer()
    try badFramer.feed(bytes: Wire.header(type: 1, nfds: 0, length: Wire.maxPayload + 1))
    checkThrows({ try badFramer.next() }, "oversized payload rejected")

    // Reject missing FDs
    let fdFramer = WireFramer()
    try fdFramer.feed(bytes: Wire.header(type: Wire.gBuffers, nfds: 1, length: 0))
    checkThrows({ try fdFramer.next() }, "missing fd rejected")
}

// 3. WireSocket pair + SCM_RIGHTS fd passing
do {
    let pair = try WireSocket.makePair()
    let peer = WireSocket(fd: pair.browserFD)
    defer {
        pair.shell.close()
        peer.close()
    }

    var pipeFDs: [Int32] = [-1, -1]
    check(Darwin.pipe(&pipeFDs) == 0, "pipe created")
    let msgBytes = Array("hello-fd".utf8)
    _ = Darwin.write(pipeFDs[1], msgBytes, msgBytes.count)
    Darwin.close(pipeFDs[1])

    let enc = WireEnc(); enc.str("file.txt")
    check(pair.shell.send(type: Wire.sReply, payload: enc.done(), fds: [pipeFDs[0]]), "send with SCM_RIGHTS")
    Darwin.close(pipeFDs[0])

    let received = try peer.readNext()
    check(received.type == Wire.sReply, "received type matches")
    check(received.fds.count == 1, "received 1 fd via SCM_RIGHTS")
    if let rfd = received.fds.first {
        var buf = [UInt8](repeating: 0, count: 16)
        let n = Darwin.read(rfd, &buf, buf.count)
        Darwin.close(rfd)
        check(n == msgBytes.count && String(decoding: buf.prefix(n), as: UTF8.self) == "hello-fd", "SCM_RIGHTS fd readable")
    }
}

// 4. BufferSet (iOS BUFFERS payload validation)
do {
    let w = 390, h = 844, stride = w * 4
    let frameSize = UInt64(h * stride)
    let enc = WireEnc()
    enc.i32(w).i32(h).i32(stride).u32(7).u32(2).i32(Int(frameSize) * 2)
    enc.u64(0x100000000).u64(frameSize)
    enc.u64(0x100200000).u64(frameSize)
    let set = try BufferSet.parse(enc.done())
    check(set.width == w && set.height == h && set.gen == 7 && set.entries.count == 2, "canonical BUFFERS parsed")
    check(set.entries[0].addr == 0x100000000 && set.entries[1].size == frameSize, "entries match")

    // Reject null address
    let badAddr = WireEnc()
    badAddr.i32(w).i32(h).i32(stride).u32(1).u32(1).i32(Int(frameSize))
    badAddr.u64(0).u64(frameSize)
    checkThrows({ try BufferSet.parse(badAddr.done()) }, "null buffer address rejected")

    // Reject undersized buffer
    let smallBuf = WireEnc()
    smallBuf.i32(w).i32(h).i32(stride).u32(1).u32(1).i32(Int(frameSize))
    smallBuf.u64(0x100000000).u64(frameSize - 1)
    checkThrows({ try BufferSet.parse(smallBuf.done()) }, "undersized buffer rejected")

    // Reject excessive dimensions (> 64 Mpx)
    let huge = WireEnc()
    huge.i32(16000).i32(16000).i32(16000 * 4).u32(1).u32(1).i32(1024)
    huge.u64(0x100000000).u64(1024)
    checkThrows({ try BufferSet.parse(huge.done()) }, "excessive pixel count rejected")
}

// 5. TextState & EditableMirror (autocorrect, IME marked text, emoji surrogate pairs)
do {
    let enc = WireEnc()
    enc.u32(UInt32(TextState.kindText))
        .u32(UInt32(TextState.actionNext))
        .u32(TextState.flagShow | TextState.flagHasText)
        .i32(10).i32(20).i32(12).i32(44)
        .i32(105).i32(105) // selStart, selEnd (global)
        .i32(-1).i32(-1)   // compStart, compEnd
        .i32(100)          // textStart
        .str("teh 😀")
    var dec = WireDec(enc.done())
    let st = try TextState.decode(from: &dec)
    check(st.wireEditorAction == TextState.imeActionNext, "actionNext maps to IME_ACTION_NEXT (5)")
    check(!st.shouldDismissOnAction, "Next action does not dismiss keyboard")

    let mirror = EditableMirror()
    mirror.applyBrowserState(st)
    check(mirror.utf16Length == 6, "UTF-16 length accounts for emoji surrogate pair (4 + 2 = 6)")

    // Autocorrect replaces "teh" (local 0..3 -> global 100..103) with "the"
    let rep = mirror.replaceLocal(start: 0, end: 3, with: "the")
    check(rep.globalStart == 100 && rep.globalEnd == 103, "global range computed with textStart")
    check(mirror.string == "the 😀", "autocorrect mirror updated")

    // Move caret to end (local 6) and deleteBackward should remove the full surrogate pair (2 UTF-16 units)
    mirror.setSelection(start: 6, end: 6)
    let delAct = mirror.applyDeleteBackward()
    check(delAct == .deleteBefore(utf16Count: 2), "emoji backward delete removes 2 UTF-16 units")
    check(mirror.string == "the ", "emoji removed cleanly")

    // IME marked text + unmark
    mirror.setMarked("にほん", selectedRange: NSRange(location: 3, length: 0))
    check(mirror.hasMarkedText && mirror.string == "the にほん", "marked text inserted")
    let compDel = mirror.applyDeleteBackward()
    check(compDel == .composeUpdate(text: "にほ"), "backspace inside marked text updates composition")
    mirror.unmark()
    check(!mirror.hasMarkedText && mirror.string == "the にほ", "unmark keeps composed text")

    // Selection deletion
    mirror.setSelection(start: 0, end: 3)
    let selDel = mirror.applyDeleteBackward()
    check(selDel == .deleteSelection && mirror.string == " にほ", "selection delete emits deleteSelection")
}

// 6. KeychainVault AES-256-GCM envelope
do {
    let key = SymmetricKey(size: .bits256)
    let secret = Data("vault-data-key-32-bytes-01234567".utf8)
    let aad = Data("default-profile".utf8)
    let blob = try KeychainVault.seal(data: secret, aad: aad, key: key)
    check(blob.first == KeychainVault.blobVersion, "blob version byte is 1")
    check(blob.count == 1 + 12 + secret.count + 16, "blob size matches v1 || nonce || ct || tag")
    let opened = try KeychainVault.open(blob: blob, aad: aad, key: key)
    check(opened == secret, "unprotect recovers exact key")

    // Wrong AAD must fail
    checkThrows({ try KeychainVault.open(blob: blob, aad: Data("other-vault".utf8), key: key) }, "wrong AAD rejected")
    // Tampered byte must fail
    var tampered = blob
    tampered[tampered.count - 1] ^= 0x01
    checkThrows({ try KeychainVault.open(blob: tampered, aad: aad, key: key) }, "tampered tag rejected")
    // Wrong version byte must fail
    var badVer = blob
    badVer[0] = 2
    checkThrows({ try KeychainVault.open(blob: badVer, aad: aad, key: key) }, "unknown blob version rejected")
    // Truncated blob must fail
    checkThrows({ try KeychainVault.open(blob: Data([1, 2, 3]), aad: aad, key: key) }, "truncated blob rejected")
}

// 7. KeyMap & URLFilter
do {
    check(KeyMap.androidKeyCode(fromHID: 0x04) == 29, "HID A -> Android KEYCODE_A (29)")
    check(KeyMap.androidKeyCode(fromHID: 0x28) == 66, "HID Return -> Android ENTER (66)")
    check(KeyMap.androidKeyCode(fromHID: 0x2A) == 67, "HID Backspace -> Android DEL (67)")
    check(KeyMap.androidKeyCode(fromHID: 0x52) == 19, "HID UpArrow -> Android DPAD_UP (19)")

    check(URLFilter.validWebURL("https://ombrine.org/path?q=1") == "https://ombrine.org/path?q=1", "valid https URL")
    check(URLFilter.validWebURL("javascript:alert(1)") == nil, "javascript URL rejected")
    check(URLFilter.validWebURL("https://user:pass@example.com/") == nil, "credentials URL rejected")
    check(URLFilter.validWebURL("file:///etc/passwd") == nil, "file URL rejected")
    check(URLFilter.validExternalURI("mailto:test@example.com") != nil, "mailto external URI allowed")
    check(URLFilter.validExternalURI("file:///etc/passwd") == nil, "file external URI rejected")
}
}
