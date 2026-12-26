import Foundation
import CryptoKit
import CoreGraphics
import Darwin
#if canImport(QuartzCore)
import QuartzCore
#endif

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

// 4b. The address bar and signed number fields
do {
    func state(_ kind: Int, _ action: Int, _ flags: UInt32) throws -> TextState {
        let enc = WireEnc()
        enc.u32(UInt32(kind)).u32(UInt32(action)).u32(flags)
            .i32(0).i32(0).i32(0).i32(0).i32(0).i32(0).i32(-1).i32(-1).i32(0).str("")
        var dec = WireDec(enc.done())
        return try TextState.decode(from: &dec)
    }
    check(try state(TextState.kindSearch, TextState.actionGo, 0).isAddress, "search layout with Go is the address bar")
    check(try !state(TextState.kindSearch, TextState.actionSearch, 0).isAddress, "a search field is not the address bar")
    check(try !state(TextState.kindURL, TextState.actionGo, 0).isAddress, "a page's URL field is not the address bar")
    check(try state(TextState.kindDecimal, TextState.actionGo, TextState.flagSigned).isSigned, "signed flag decoded")
    check(try !state(TextState.kindDecimal, TextState.actionGo, TextState.flagShow | TextState.flagHasText).isSigned, "decimal without the flag is unsigned")
}

// 4c. LOGIN_HINT and LOGIN_FILL (iOS AutoFill)
do {
    let enc = WireEnc()
    enc.u32(LoginHint.fieldUsername).u32(1).u32(7).str("https://example.org")
    var dec = WireDec(enc.done())
    let h = try LoginHint.decode(from: &dec)
    check(h.pair && h.seq == 7 && h.origin == "https://example.org", "LOGIN_HINT decoded")
    check(h.companion == LoginHint.fieldPassword, "a user name's companion is the password")
    var fill = WireDec(h.fillPayload("pw"))
    check(try fill.u32() == 7 && fill.u32() == LoginHint.fieldPassword && fill.str(max: 16) == "pw", "LOGIN_FILL payload")
    var single = h
    single.pair = false
    check(single.companion == LoginHint.fieldNone, "no companion without a pair")
}

// 4b. KeyboardGuard: a login picked for one field never reaches another
do {
    var g = KeyboardGuard()
    check(!g.accepts, "no text before the browser asked for the keyboard")
    check(g.show() && g.accepts, "open")
    g.covered(seq: 7)
    g.focused(seq: 7)
    check(g.accepts, "the picker's own field takes the login")
    g.focused(seq: 8)
    check(!g.accepts, "another field does not")
    check(!g.show() && !g.accepts, "a page cannot open the keyboard under the picker")
    g.focused(seq: 7)
    check(!g.accepts, "still blocked after another change")
    g.userActed()
    check(!g.accepts, "a touch alone does not open it")
    check(g.show() && g.accepts, "a touch and the browser do")
    g.covered(seq: 0)
    g.focused(seq: 9)
    check(g.accepts, "no sign-in field was covered")
    g.covered(seq: 9)
    g.close()
    check(!g.accepts, "closed by the browser while covered")
    var c = KeyboardGuard()
    c.focused(seq: 3)
    check(c.show() && c.takesText, "the first sign-in field takes text")
    c.focused(seq: 0)
    check(c.accepts && !c.takesText, "no text between LOGIN_HINT and TEXT_INPUT")
    c.described()
    check(c.takesText, "text again after the TEXT_INPUT")
    c.focused(seq: 4)
    check(c.takesText, "a sign-in field after another field")
    c.focused(seq: 5)
    c.close()
    c.described()
    check(!c.takesText, "the TEXT_INPUT closed the keyboard")
    let h = LoginHint(field: LoginHint.fieldPassword, pair: false, seq: 9, origin: "")
    var d = WireDec(h.textPayload("pw"))
    check(try d.u32() == 9 && d.str(max: 16) == "pw", "LOGIN_TEXT payload")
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

#if canImport(QuartzCore)
// Helper simulating Go's mmapPool: allocates real anonymous mmap double
// buffers per generation and immediately munmaps every retired generation
// strictly older than `ackGen` upon receiving an ACK.
final class MmapPoolHarness {
    private struct Gen {
        let id: UInt32
        let ptrs: [UnsafeMutableRawPointer]
        let size: Int
    }

    private let lock = NSLock()
    private var cur: Gen?
    private var retired: [Gen] = []
    private var retainedOnDisconnect: [Gen] = []
    private(set) var acks: [(gen: UInt32, buf: UInt32)] = []
    private(set) var unmappedGens: Set<UInt32> = []

    deinit {
        unmapAll()
    }

    func allocGen(_ gen: UInt32, width: Int, height: Int, colors: [(UInt8, UInt8, UInt8, UInt8)]) -> BufferSet {
        let stride = width * 4
        let size = height * stride
        var ptrs: [UnsafeMutableRawPointer] = []
        var entries: [BufferSet.Entry] = []
        for c in colors {
            let p = Darwin.mmap(nil, size, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANON, -1, 0)
            precondition(p != MAP_FAILED && p != nil, "mmap failed")
            let raw = p!.assumingMemoryBound(to: UInt8.self)
            for i in Swift.stride(from: 0, to: size, by: 4) {
                raw[i + 0] = c.0
                raw[i + 1] = c.1
                raw[i + 2] = c.2
                raw[i + 3] = c.3
            }
            ptrs.append(p!)
            entries.append(BufferSet.Entry(addr: UInt64(UInt(bitPattern: p!)), size: UInt64(size)))
        }
        lock.lock()
        if let prev = cur {
            retired.append(prev)
        }
        cur = Gen(id: gen, ptrs: ptrs, size: size)
        lock.unlock()
        return BufferSet(width: width, height: height, stride: stride, gen: gen, entries: entries)
    }

    func onAck(gen: UInt32, buf: UInt32) {
        var toUnmap: [Gen] = []
        lock.lock()
        acks.append((gen: gen, buf: buf))
        var kept: [Gen] = []
        for rg in retired {
            if rg.id < gen {
                toUnmap.append(rg)
                unmappedGens.insert(rg.id)
            } else {
                kept.append(rg)
            }
        }
        retired = kept
        lock.unlock()
        for rg in toUnmap {
            for p in rg.ptrs {
                _ = Darwin.munmap(p, rg.size)
            }
        }
    }

    func snapshotAcks() -> [(gen: UInt32, buf: UInt32)] {
        lock.lock()
        defer { lock.unlock() }
        return acks
    }

    func isUnmapped(_ gen: UInt32) -> Bool {
        lock.lock()
        defer { lock.unlock() }
        return unmappedGens.contains(gen)
    }

    /// Mirrors Go's mmapPool.close(): detaches remaining buffers on disconnect
    /// without unmapping them, so Swift readers or retained CGImages cannot fault.
    func onDisconnect() {
        lock.lock()
        retainedOnDisconnect.append(contentsOf: retired)
        if let c = cur { retainedOnDisconnect.append(c) }
        retired.removeAll()
        cur = nil
        lock.unlock()
    }

    func unmapAll() {
        lock.lock()
        var all = retired
        all.append(contentsOf: retainedOnDisconnect)
        if let c = cur { all.append(c) }
        retired.removeAll()
        retainedOnDisconnect.removeAll()
        cur = nil
        lock.unlock()
        for g in all {
            for p in g.ptrs {
                _ = Darwin.munmap(p, g.size)
            }
        }
    }
}

/// Renders a CGImage into a 1x1 RGBA buffer, forcing CoreGraphics to read the
/// image's backing memory (triggers SIGSEGV if the backing was munmapped).
func readTopLeftPixel(_ image: CGImage) -> (UInt8, UInt8, UInt8, UInt8)? {
    var pixel: [UInt8] = [0, 0, 0, 0]
    let cs = CGColorSpaceCreateDeviceRGB()
    let info = CGImageAlphaInfo.premultipliedLast.rawValue | CGBitmapInfo.byteOrder32Big.rawValue
    guard let ctx = CGContext(
        data: &pixel,
        width: 1,
        height: 1,
        bitsPerComponent: 8,
        bytesPerRow: 4,
        space: cs,
        bitmapInfo: info
    ) else { return nil }
    ctx.draw(image, in: CGRect(x: 0, y: 0, width: 1, height: 1))
    return (pixel[0], pixel[1], pixel[2], pixel[3])
}

func readLayerPixel(_ layer: CALayer) -> (UInt8, UInt8, UInt8, UInt8)? {
    guard let raw = layer.contents else { return nil }
    let img = raw as! CGImage
    return readTopLeftPixel(img)
}

// 8. Presenter HIGH #1 Path 1: back-to-back resizes (BUFFERS 1 -> FRAME 1,0 ->
//    FRAME 1,1 -> BUFFERS 2 -> BUFFERS 3 -> stale FRAME 2,0) must detach gen 1
//    before ACKing gen 2 (which munmaps gen 1).
do {
    let pool = MmapPoolHarness()
    let layer = CALayer()
    let p = Presenter(ack: { g, b in pool.onAck(gen: g, buf: b) }, resync: {})
    p.attach(layer: layer, widthPx: 64, heightPx: 64, scale: 2)

    let s1 = pool.allocGen(1, width: 64, height: 64, colors: [(200, 10, 20, 255), (10, 210, 30, 255)])
    p.updateBuffers(s1)
    p.present(gen: 1, buf: 0) // firstOfGen (copied) -> ACK(1,0)
    p.present(gen: 1, buf: 1) // steady-state (zero-copy held=(1,1))

    let s2 = pool.allocGen(2, width: 80, height: 64, colors: [(0, 0, 200, 255), (0, 100, 200, 255)])
    p.updateBuffers(s2) // must snapshot (1,1) and ACK(1,1)
    let s3 = pool.allocGen(3, width: 96, height: 64, colors: [(250, 250, 0, 255), (250, 0, 250, 255)])
    p.updateBuffers(s3)
    p.present(gen: 2, buf: 0) // stale gen 2 -> ACK(2,0) -> munmaps gen 1!

    let acks = pool.snapshotAcks()
    let idx11 = acks.firstIndex(where: { $0.gen == 1 && $0.buf == 1 })
    let idx20 = acks.firstIndex(where: { $0.gen == 2 && $0.buf == 0 })
    check(idx11 != nil && idx20 != nil && idx11! < idx20!, "gen=1 held buffer detached & ACKed before stale ACK(2,0)")
    check(pool.isUnmapped(1), "gen=1 was munmapped on ACK(2,0)")
    let px = readLayerPixel(layer)
    check(px != nil && px! == (10, 210, 30, 255), "layer.contents remains safely readable after gen=1 munmap")
    p.reset()
}

// 9. Presenter HIGH #1 Path 2: detachForBackground(clear: false) after resize
//    before the new generation's first frame arrives.
do {
    let pool = MmapPoolHarness()
    let layer = CALayer()
    let p = Presenter(ack: { g, b in pool.onAck(gen: g, buf: b) }, resync: {})
    p.attach(layer: layer, widthPx: 64, heightPx: 64, scale: 2)

    let s1 = pool.allocGen(1, width: 64, height: 64, colors: [(50, 60, 70, 255), (90, 100, 220, 255)])
    p.updateBuffers(s1)
    p.present(gen: 1, buf: 0)
    p.present(gen: 1, buf: 1) // zero-copy (1,1)

    let s2 = pool.allocGen(2, width: 72, height: 72, colors: [(10, 20, 30, 255), (40, 50, 60, 255)])
    p.updateBuffers(s2)
    p.detachForBackground(clear: false)
    p.present(gen: 2, buf: 0) // arrives while backgrounded -> ACK(2,0) -> munmaps gen 1

    check(pool.isUnmapped(1), "gen=1 munmapped after backgrounded ACK(2,0)")
    let px = readLayerPixel(layer)
    check(px != nil && px! == (90, 100, 220, 255), "App Switcher snapshot remains owned & readable after gen=1 munmap")
    p.reset()
}

// 10. Presenter HIGH #1 Path 3: invalid/failed first frame of a new generation
//     (early-return ACK(2, 99)) must not leave gen 1 referenced on layer.
do {
    let pool = MmapPoolHarness()
    let layer = CALayer()
    let p = Presenter(ack: { g, b in pool.onAck(gen: g, buf: b) }, resync: {})
    p.attach(layer: layer, widthPx: 64, heightPx: 64, scale: 2)

    let s1 = pool.allocGen(1, width: 64, height: 64, colors: [(11, 22, 33, 255), (180, 77, 66, 255)])
    p.updateBuffers(s1)
    p.present(gen: 1, buf: 0)
    p.present(gen: 1, buf: 1) // zero-copy (1,1)

    let s2 = pool.allocGen(2, width: 70, height: 70, colors: [(1, 2, 3, 255), (4, 5, 6, 255)])
    p.updateBuffers(s2)
    p.present(gen: 2, buf: 99) // out-of-range -> early ACK(2,99) -> munmaps gen 1

    check(pool.isUnmapped(1), "gen=1 munmapped after early-return ACK(2,99)")
    let px = readLayerPixel(layer)
    check(px != nil && px! == (180, 77, 66, 255), "layer.contents safely readable after early-return ACK(2,99)")
    p.reset()
}

// 11. Presenter ZeroCopyLease: externally retained CGImage keeps gen 1 mapped
//     until CoreAnimation / caller releases the CGImage, then flushes ACKs.
do {
    let pool = MmapPoolHarness()
    let layer = CALayer()
    let p = Presenter(ack: { g, b in pool.onAck(gen: g, buf: b) }, resync: {})
    p.attach(layer: layer, widthPx: 64, heightPx: 64, scale: 2)

    let s1 = pool.allocGen(1, width: 64, height: 64, colors: [(20, 30, 40, 255), (123, 45, 67, 255)])
    p.updateBuffers(s1)
    p.present(gen: 1, buf: 0)
    p.present(gen: 1, buf: 1) // zero-copy (1,1)

    // Simulate CoreAnimation retaining the zero-copy CGImage across a transition.
    var retainedImg: CGImage? = (layer.contents as! CGImage)
    check(p.liveLeaseCount == 1, "zero-copy frame has 1 live lease")

    let s2 = pool.allocGen(2, width: 80, height: 80, colors: [(200, 200, 200, 255), (100, 100, 100, 255)])
    p.updateBuffers(s2)
    p.present(gen: 2, buf: 0)

    // While retainedImg is alive, gen 1 MUST NOT be unmapped yet.
    check(!pool.isUnmapped(1), "gen=1 stays mapped while external CGImage ref is alive")
    let retainedPx = readTopLeftPixel(retainedImg!)
    check(retainedPx != nil && retainedPx! == (123, 45, 67, 255), "externally retained CGImage reads cleanly")

    // Releasing retainedImg must immediately drain deferred ACKs and unmap gen 1.
    retainedImg = nil
    check(p.liveLeaseCount == 0, "live lease drops to 0 when CGImage is released")
    check(pool.isUnmapped(1), "gen=1 munmapped immediately once last CGImage ref is released")
    let acks = pool.snapshotAcks()
    check(acks.contains(where: { $0.gen == 1 && $0.buf == 1 }), "deferred ACK(1,1) flushed on release")
    check(acks.contains(where: { $0.gen == 2 && $0.buf == 0 }), "deferred ACK(2,0) flushed on release")
    p.reset()
}

// 12. Presenter HIGH #2: concurrent present() vs detachForBackground(clear: true)
//     must never emit duplicate ACKs and must never clobber the private-tab wipe.
do {
    let pool = MmapPoolHarness()
    let layer = CALayer()
    let serialQ = DispatchQueue(label: "test.presenter.main")

    let ackLock = NSLock()
    var inFlight = [0, 0]
    var duplicateAcks = 0
    var totalAcks = 0
    let freeSem = DispatchSemaphore(value: 2)
    var freeQueue = [0, 1]

    let p = Presenter(
        ack: { g, b in
            pool.onAck(gen: g, buf: b)
            ackLock.lock()
            totalAcks += 1
            let idx = Int(b)
            if idx >= 0 && idx < 2 {
                if inFlight[idx] <= 0 {
                    duplicateAcks += 1
                } else {
                    inFlight[idx] -= 1
                    freeQueue.append(idx)
                    freeSem.signal()
                }
            }
            ackLock.unlock()
        },
        resync: {},
        renderSync: { work in serialQ.sync(execute: work) }
    )
    p.attach(layer: layer, widthPx: 64, heightPx: 64, scale: 2)
    let s1 = pool.allocGen(1, width: 64, height: 64, colors: [(255, 0, 0, 255), (0, 255, 0, 255)])
    p.updateBuffers(s1)

    let totalFrames = 200
    let doneGroup = DispatchGroup()
    doneGroup.enter()
    DispatchQueue.global(qos: .userInteractive).async {
        for _ in 0..<totalFrames {
            freeSem.wait()
            ackLock.lock()
            let bi = freeQueue.removeFirst()
            inFlight[bi] += 1
            ackLock.unlock()
            p.present(gen: 1, buf: bi)
        }
        doneGroup.leave()
    }

    var wipeClobbered = false
    for _ in 0..<60 {
        p.detachForBackground(clear: true)
        serialQ.sync {
            if layer.contents != nil {
                wipeClobbered = true
            }
        }
        usleep(300)
        // Even after concurrent reader frames arrive while backgrounded,
        // private-tab wipe MUST remain intact.
        serialQ.sync {
            if layer.contents != nil {
                wipeClobbered = true
            }
        }
        p.resumeFromBackground()
        usleep(300)
    }

    doneGroup.wait()
    p.detachForBackground(clear: true)
    serialQ.sync {
        if layer.contents != nil {
            wipeClobbered = true
        }
    }

    ackLock.lock()
    let dup = duplicateAcks
    let gotAcks = totalAcks
    let remainingInFlight = inFlight[0] + inFlight[1]
    ackLock.unlock()

    check(dup == 0, "zero duplicate ACKs under concurrent present/detachForBackground (got \(dup))")
    check(gotAcks == totalFrames, "every frame ACKed exactly once (\(gotAcks)/\(totalFrames))")
    check(remainingInFlight == 0, "no frames left un-ACKed after final detach (got \(remainingInFlight))")
    check(!wipeClobbered, "private-tab background wipe never clobbered by concurrent present()")
    p.reset()
}
#endif

// 13. WireSocket MEDIUM #3: concurrent close() vs readNext() (including queued
//     SCM_RIGHTS fds) must never race on WireFramer or close an in-use FD.
do {
    var closedCleanly = 0
    let iterations = 40
    for i in 0..<iterations {
        let pair = try WireSocket.makePair()
        let peer = WireSocket(fd: pair.browserFD)

        // On even iterations, enqueue two messages with SCM_RIGHTS fds so
        // WireFramer.fdq holds a queued fd while close() races with readNext().
        if i % 2 == 0 {
            for _ in 0..<2 {
                var pipeFDs: [Int32] = [-1, -1]
                if Darwin.pipe(&pipeFDs) == 0 {
                    Darwin.close(pipeFDs[1])
                    _ = peer.send(type: Wire.gRequest, payload: Data([0, 0, 0, 1]), fds: [pipeFDs[0]])
                    Darwin.close(pipeFDs[0])
                }
            }
        }

        let sem = DispatchSemaphore(value: 0)
        var readerEnded = false
        DispatchQueue.global(qos: .userInitiated).async {
            while true {
                do {
                    let msg = try pair.shell.readNext()
                    for fd in msg.fds { Wire.closeQuietly(fd) }
                } catch {
                    readerEnded = true
                    break
                }
            }
            sem.signal()
        }

        usleep(UInt32((i % 5) * 200))
        pair.shell.close()
        _ = sem.wait(timeout: .now() + 5.0)
        peer.close()
        if readerEnded && !pair.shell.isOpen {
            closedCleanly += 1
        }
    }
    check(closedCleanly == iterations, "WireSocket concurrent close() vs readNext() clean across \(iterations) iterations (\(closedCleanly))")
}

#if canImport(QuartzCore)
// 14. Review 2 HIGH #1: disconnect must not unmap buffers while a zero-copy
//     CGImage is retained externally or while a queued FRAME / snapshot copy
//     races disconnect.
do {
    // 14a: Externally retained zero-copy CGImage survives terminate + disconnect + reset.
    let pool = MmapPoolHarness()
    let layer = CALayer()
    let p = Presenter(ack: { g, b in pool.onAck(gen: g, buf: b) }, resync: {})
    p.attach(layer: layer, widthPx: 64, heightPx: 64, scale: 2)

    let s1 = pool.allocGen(1, width: 64, height: 64, colors: [(10, 20, 30, 255), (210, 120, 45, 255)])
    p.updateBuffers(s1)
    p.present(gen: 1, buf: 0)
    p.present(gen: 1, buf: 1) // zero-copy held (1,1)

    var retainedImg: CGImage? = (layer.contents as! CGImage)
    check(p.liveLeaseCount == 1, "disconnect test: zero-copy lease is active")

    // Simulate Shell.terminate(): detachForBackground(clear: true) -> socket close -> Go disconnect -> reset().
    p.detachForBackground(clear: true)
    pool.onDisconnect()
    p.reset()

    check(!pool.isUnmapped(1), "gen=1 remains mapped across disconnect")
    let px = readTopLeftPixel(retainedImg!)
    check(px != nil && px! == (210, 120, 45, 255), "retained CGImage reads exact pixels after disconnect and reset")
    retainedImg = nil
    check(p.liveLeaseCount == 0, "lease drops cleanly to 0 after post-disconnect release")

    // 14b: Go-initiated disconnect racing a queued FRAME and main-thread snapshot copy.
    let pool2 = MmapPoolHarness()
    let layer2 = CALayer()
    let p2 = Presenter(ack: { g, b in pool2.onAck(gen: g, buf: b) }, resync: {})
    p2.attach(layer: layer2, widthPx: 64, heightPx: 64, scale: 2)

    let s2 = pool2.allocGen(1, width: 64, height: 64, colors: [(88, 99, 111, 255), (77, 188, 99, 255)])
    p2.updateBuffers(s2)
    p2.present(gen: 1, buf: 0)
    p2.present(gen: 1, buf: 1) // zero-copy held (1,1)

    // Go disconnects before Swift processes a queued FRAME and main-thread resize snapshot.
    pool2.onDisconnect()
    p2.detachForResize()
    let snapPx = readLayerPixel(layer2)
    check(snapPx != nil && snapPx! == (77, 188, 99, 255), "main-thread resize snapshot succeeds after Go disconnect")
    p2.present(gen: 1, buf: 0) // already-queued FRAME processed before EOF reaches readLoop
    let queuedPx = readLayerPixel(layer2)
    check(queuedPx != nil && queuedPx! == (88, 99, 111, 255), "queued FRAME processed cleanly after Go disconnect")
    p2.reset()
}
#endif

// 15. Review 2 MEDIUM #2: WireSocket.close() must complete shutdown(fd) before
//     last-reader or last-writer cleanup can close(fd), preventing FD reuse
//     races against unrelated sockets.
do {
    // 15a: Deterministic last-reader completion interleaving.
    let logLock = NSLock()
    var events: [String] = []
    let shutdownEntered = DispatchSemaphore(value: 0)
    let readerDone = DispatchSemaphore(value: 0)

    var fds: [Int32] = [-1, -1]
    check(Darwin.socketpair(AF_UNIX, SOCK_STREAM, 0, &fds) == 0, "15a socketpair")
    let sock = WireSocket(
        fd: fds[0],
        shutdownFn: { fd, how in
            logLock.lock(); events.append("shutdown-start"); logLock.unlock()
            shutdownEntered.signal()
            // Hold open a window where an unguarded last reader would close(fd).
            usleep(25_000)
            let rc = Darwin.shutdown(fd, how)
            logLock.lock(); events.append("shutdown-end"); logLock.unlock()
            return rc
        },
        closeFn: { fd in
            logLock.lock(); events.append("close"); logLock.unlock()
            return Darwin.close(fd)
        }
    )

    DispatchQueue.global(qos: .userInteractive).async {
        _ = try? sock.readNext()
        readerDone.signal()
    }
    usleep(5_000) // let reader enter recvmsg

    // Start close() on another thread; as soon as shutdownFn begins, close peer
    // so recvmsg completes normally and reader races into its defer cleanup.
    let closeDone = DispatchSemaphore(value: 0)
    DispatchQueue.global(qos: .userInteractive).async {
        sock.close()
        closeDone.signal()
    }
    _ = shutdownEntered.wait(timeout: .now() + 2.0)
    Darwin.close(fds[1]) // peer EOF wakes reader immediately if not already woken
    _ = readerDone.wait(timeout: .now() + 5.0)
    _ = closeDone.wait(timeout: .now() + 5.0)

    logLock.lock()
    let readerSeq = events
    logLock.unlock()
    check(readerSeq == ["shutdown-start", "shutdown-end", "close"],
          "last-reader completion never closes fd before shutdown finishes (got \(readerSeq))")

    // 15b: Deterministic last-writer completion interleaving.
    events.removeAll()
    var wfds: [Int32] = [-1, -1]
    check(Darwin.socketpair(AF_UNIX, SOCK_STREAM, 0, &wfds) == 0, "15b socketpair")
    var smallBuf: Int32 = 4096
    _ = Darwin.setsockopt(wfds[0], SOL_SOCKET, SO_SNDBUF, &smallBuf, socklen_t(MemoryLayout<Int32>.size))
    _ = Darwin.setsockopt(wfds[1], SOL_SOCKET, SO_RCVBUF, &smallBuf, socklen_t(MemoryLayout<Int32>.size))

    let wShutdownEntered = DispatchSemaphore(value: 0)
    let writerDone = DispatchSemaphore(value: 0)
    let wsock = WireSocket(
        fd: wfds[0],
        shutdownFn: { fd, how in
            logLock.lock(); events.append("shutdown-start"); logLock.unlock()
            wShutdownEntered.signal()
            usleep(25_000)
            let rc = Darwin.shutdown(fd, how)
            logLock.lock(); events.append("shutdown-end"); logLock.unlock()
            return rc
        },
        closeFn: { fd in
            logLock.lock(); events.append("close"); logLock.unlock()
            return Darwin.close(fd)
        }
    )

    // Large payload blocks in send() until peer drains or closes.
    let bigPayload = Data(repeating: 0x5A, count: 256 << 10)
    DispatchQueue.global(qos: .userInteractive).async {
        _ = wsock.send(type: Wire.sLocales, payload: bigPayload)
        writerDone.signal()
    }
    usleep(5_000)

    let wCloseDone = DispatchSemaphore(value: 0)
    DispatchQueue.global(qos: .userInteractive).async {
        wsock.close()
        wCloseDone.signal()
    }
    _ = wShutdownEntered.wait(timeout: .now() + 2.0)
    Darwin.close(wfds[1]) // breaks send() immediately so writer races into defer cleanup
    _ = writerDone.wait(timeout: .now() + 5.0)
    _ = wCloseDone.wait(timeout: .now() + 5.0)

    logLock.lock()
    let writerSeq = events
    logLock.unlock()
    check(writerSeq == ["shutdown-start", "shutdown-end", "close"],
          "last-writer completion never closes fd before shutdown finishes (got \(writerSeq))")

    // 15c: Real-syscall FD-reuse stress with concurrent canary sockets.
    var canaryOK = true
    let stopFlag = NSLock()
    var stopCanary = false
    let canaryDone = DispatchSemaphore(value: 0)
    DispatchQueue.global(qos: .userInteractive).async {
        while true {
            stopFlag.lock()
            let done = stopCanary
            stopFlag.unlock()
            if done { break }
            var cfds: [Int32] = [-1, -1]
            if Darwin.socketpair(AF_UNIX, SOCK_STREAM, 0, &cfds) == 0 {
                var b: UInt8 = 0x42
                var got: UInt8 = 0
                let w = Darwin.send(cfds[0], &b, 1, 0)
                let r = Darwin.recv(cfds[1], &got, 1, 0)
                Darwin.close(cfds[0])
                Darwin.close(cfds[1])
                if w != 1 || r != 1 || got != 0x42 {
                    canaryOK = false
                }
            }
        }
        canaryDone.signal()
    }

    for _ in 0..<50 {
        let pair = try WireSocket.makePair()
        let peer = WireSocket(fd: pair.browserFD)
        let rSem = DispatchSemaphore(value: 0)
        DispatchQueue.global(qos: .userInteractive).async {
            _ = try? pair.shell.readNext()
            rSem.signal()
        }
        peer.close() // trigger normal last-reader EOF right alongside shell.close()
        pair.shell.close()
        _ = rSem.wait(timeout: .now() + 5.0)
    }

    stopFlag.lock()
    stopCanary = true
    stopFlag.unlock()
    _ = canaryDone.wait(timeout: .now() + 5.0)
    check(canaryOK, "canary sockets unaffected by concurrent WireSocket close/reader completion")
}

// 16. Review 2 MEDIUM #3: sendWithFDs / recvWithFDs with 1..maxFDs fds (safe
//     iovec lifetime under both debug and -O release optimization).
do {
    let pair = try WireSocket.makePair()
    let peer = WireSocket(fd: pair.browserFD)
    defer {
        pair.shell.close()
        peer.close()
    }

    for count in [1, 4, Wire.maxFDs] {
        var sendFDs: [Int32] = []
        for i in 0..<count {
            var pfds: [Int32] = [-1, -1]
            check(Darwin.pipe(&pfds) == 0, "pipe \(i)/\(count)")
            let tag = Array("fd-\(count)-\(i)".utf8)
            _ = Darwin.write(pfds[1], tag, tag.count)
            Darwin.close(pfds[1])
            sendFDs.append(pfds[0])
        }
        let payload = WireEnc()
        payload.u32(UInt32(count))
        check(pair.shell.send(type: Wire.sReply, payload: payload.done(), fds: sendFDs),
              "sendWithFDs succeeded for \(count) fds")
        for f in sendFDs { Darwin.close(f) }

        let msg = try peer.readNext()
        check(msg.fds.count == count, "recvWithFDs received \(count) fds (got \(msg.fds.count))")
        for (i, rfd) in msg.fds.enumerated() {
            var buf = [UInt8](repeating: 0, count: 32)
            let n = Darwin.read(rfd, &buf, buf.count)
            Darwin.close(rfd)
            let got = n > 0 ? String(decoding: buf.prefix(n), as: UTF8.self) : ""
            check(got == "fd-\(count)-\(i)", "fd \(i)/\(count) content intact (got \(got))")
        }
    }
}

// 17. Review 2 LOW #4: FilePickerLimits rejects selections over Wire.maxFDs
//     instead of silently dropping files.
do {
    check(FilePickerLimits.selectionLimitError(count: 0) == nil, "0 files allowed")
    check(FilePickerLimits.selectionLimitError(count: 1) == nil, "1 file allowed")
    check(FilePickerLimits.selectionLimitError(count: Wire.maxFDs) == nil, "exactly 8 files allowed")
    let err9 = FilePickerLimits.selectionLimitError(count: Wire.maxFDs + 1)
    check(err9 != nil && err9!.contains("9") && err9!.contains("8"), "9 files rejected with clear message")
    let err20 = FilePickerLimits.selectionLimitError(count: 20)
    check(err20 != nil && err20!.contains("20") && err20!.contains("8"), "20 files rejected with clear message")
}
}
