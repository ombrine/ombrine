import Foundation
import Darwin

/// Framing, payload codec, and message constants for the Ombrine shell/browser
/// Unix stream socket protocol (android/PROTOCOL.md, version 1).
enum Wire {
    static let version: UInt32 = 1
    static let headerLen = 12
    static let maxPayload = 1 << 20 // 1 MiB
    static let maxFDs = 8
    static let maxQueuedFDs = 32
    static let maxDim = 16384
    static let maxPixels: Int64 = 64 << 20

    // shell -> browser
    static let sHello: UInt32 = 1
    static let sConfig: UInt32 = 2
    static let sTouch: UInt32 = 3
    static let sKey: UInt32 = 4
    static let sCommit: UInt32 = 5
    static let sCompose: UInt32 = 6
    static let sFinish: UInt32 = 7
    static let sDelete: UInt32 = 8
    static let sAction: UInt32 = 9
    static let sSelect: UInt32 = 10
    static let sRegion: UInt32 = 11
    static let sAck: UInt32 = 12
    static let sBack: UInt32 = 13
    static let sLifecycle: UInt32 = 14
    static let sTrim: UInt32 = 15
    static let sIntent: UInt32 = 16
    static let sReply: UInt32 = 17
    static let sNetwork: UInt32 = 18
    static let sNotifyEvent: UInt32 = 19
    static let sLocales: UInt32 = 20
    static let sOOMAdj: UInt32 = 21
    static let sDebug: UInt32 = 22
    static let sLoginFill: UInt32 = 23
    static let sLoginText: UInt32 = 24

    // browser -> shell
    static let gHello: UInt32 = 101
    static let gBuffers: UInt32 = 102
    static let gFrame: UInt32 = 103
    static let gTitle: UInt32 = 104
    static let gTextInput: UInt32 = 105
    static let gClipSet: UInt32 = 106
    static let gRequest: UInt32 = 107
    static let gOpenURI: UInt32 = 108
    static let gShare: UInt32 = 109
    static let gNotify: UInt32 = 110
    static let gNotifyDone: UInt32 = 111
    static let gFullscreen: UInt32 = 112
    static let gLog: UInt32 = 113
    static let gMoveToBack: UInt32 = 114
    static let gHaptic: UInt32 = 115
    static let gOpenFile: UInt32 = 116
    static let gVideoLayers: UInt32 = 117
    static let gSecure: UInt32 = 118
    static let gLoginHint: UInt32 = 119

    // REQUEST kinds
    static let reqClipboard: UInt32 = 1
    static let reqOpenFiles: UInt32 = 2
    static let reqCreate: UInt32 = 3
    static let reqProtect: UInt32 = 4
    static let reqUnprotect: UInt32 = 5
    static let reqDownload: UInt32 = 6
    static let reqDefaultBrowser: UInt32 = 7
    static let reqOpenFile: UInt32 = 8
    static let reqMedia: UInt32 = 9
    static let reqMediaStop: UInt32 = 10
    static let reqAudio: UInt32 = 11
    static let reqCaptureDevices: UInt32 = 12
    static let reqCapturePerm: UInt32 = 13
    static let reqAudioCapture: UInt32 = 14
    static let reqVideoCapture: UInt32 = 15

    // REPLY statuses
    static let replyOK: UInt32 = 0
    static let replyCancelled: UInt32 = 1
    static let replyError: UInt32 = 2
    static let replyNotFound: UInt32 = 3

    // Android MotionEvent actions
    static let actionDown: UInt32 = 0
    static let actionUp: UInt32 = 1
    static let actionMove: UInt32 = 2
    static let actionCancel: UInt32 = 3
    static let actionPointerDown: UInt32 = 5
    static let actionPointerUp: UInt32 = 6

    // Android MotionEvent tool types
    static let toolUnknown: UInt32 = 0
    static let toolFinger: UInt32 = 1
    static let toolStylus: UInt32 = 2
    static let toolMouse: UInt32 = 3

    // Lifecycle states (ptypes.LifecycleState)
    static let lifecycleResumed: UInt32 = 0
    static let lifecyclePaused: UInt32 = 1
    static let lifecycleStopped: UInt32 = 2
    static let lifecycleStarted: UInt32 = 3

    static func header(type: UInt32, nfds: Int, length: Int) -> Data {
        var d = Data(capacity: headerLen)
        var t = type.bigEndian
        var f = UInt32(nfds).bigEndian
        var l = UInt32(length).bigEndian
        withUnsafeBytes(of: &t) { d.append(contentsOf: $0) }
        withUnsafeBytes(of: &f) { d.append(contentsOf: $0) }
        withUnsafeBytes(of: &l) { d.append(contentsOf: $0) }
        return d
    }

    static func closeQuietly(_ fd: Int32) {
        if fd >= 0 {
            _ = Darwin.close(fd)
        }
    }
}

enum WireError: Error, Equatable {
    case truncated
    case invalidLength(Int)
    case badHeader
    case missingFDs
    case tooManyFDs
    case controlTruncated
    case closed
    case ioError(Int32)
}

/// Big-endian payload builder; strings are clipped on a UTF-8 boundary so the
/// message never exceeds Wire.maxPayload.
final class WireEnc {
    private(set) var data = Data()

    init(capacity: Int = 64) {
        data.reserveCapacity(capacity)
    }

    @discardableResult
    func u32(_ v: UInt32) -> WireEnc {
        var be = v.bigEndian
        withUnsafeBytes(of: &be) { data.append(contentsOf: $0) }
        return self
    }

    @discardableResult
    func i32(_ v: Int) -> WireEnc {
        let clamped = max(Int(Int32.min), min(Int(Int32.max), v))
        return u32(UInt32(bitPattern: Int32(clamped)))
    }

    @discardableResult
    func u64(_ v: UInt64) -> WireEnc {
        var be = v.bigEndian
        withUnsafeBytes(of: &be) { data.append(contentsOf: $0) }
        return self
    }

    @discardableResult
    func f32(_ v: Float) -> WireEnc {
        let clean: Float = v.isFinite ? v : 0
        return u32(clean.bitPattern)
    }

    @discardableResult
    func str(_ s: String) -> WireEnc {
        return bytes(Data(s.utf8), utf8Safe: true)
    }

    @discardableResult
    func bytes(_ raw: Data, utf8Safe: Bool = false) -> WireEnc {
        let room = Wire.maxPayload - data.count - 4
        if room < 0 { return self }
        var n = min(raw.count, room)
        if utf8Safe && n < raw.count {
            while n > 0 && (raw[raw.index(raw.startIndex, offsetBy: n)] & 0xC0) == 0x80 {
                n -= 1
            }
        }
        u32(UInt32(n))
        if n > 0 {
            data.append(raw.prefix(n))
        }
        return self
    }

    func done() -> Data { data }
}

/// Big-endian payload reader with strict bounds checking.
struct WireDec {
    private let data: Data
    private var offset: Int

    init(_ data: Data) {
        self.data = data
        self.offset = data.startIndex
    }

    var remaining: Int { data.endIndex - offset }

    mutating func u32() throws -> UInt32 {
        guard remaining >= 4 else { throw WireError.truncated }
        let b0 = UInt32(data[offset])
        let b1 = UInt32(data[offset + 1])
        let b2 = UInt32(data[offset + 2])
        let b3 = UInt32(data[offset + 3])
        offset += 4
        return (b0 << 24) | (b1 << 16) | (b2 << 8) | b3
    }

    mutating func i32() throws -> Int {
        return Int(Int32(bitPattern: try u32()))
    }

    mutating func u64() throws -> UInt64 {
        let hi = UInt64(try u32())
        let lo = UInt64(try u32())
        return (hi << 32) | lo
    }

    mutating func f32() throws -> Float {
        let f = Float(bitPattern: try u32())
        return f.isFinite ? f : 0
    }

    mutating func bytes(max maxLen: Int) throws -> Data {
        let n = Int(try u32())
        guard n >= 0, n <= maxLen, n <= remaining else {
            throw WireError.invalidLength(n)
        }
        let end = offset + n
        let slice = Data(data[offset..<end])
        offset = end
        return slice
    }

    mutating func str(max maxLen: Int) throws -> String {
        let raw = try bytes(max: maxLen)
        return String(decoding: raw, as: UTF8.self)
    }
}

struct WireMsg {
    let type: UInt32
    let payload: Data
    let fds: [Int32]
}

/// Stream framer that splits incoming bytes and queued SCM_RIGHTS fds into
/// discrete WireMsg values. Pure logic (no I/O) so it can be unit-tested.
final class WireFramer {
    private var buf = Data()
    private var start = 0
    private var fdq: [Int32] = []

    func feed(bytes: Data, fds: [Int32] = []) throws {
        if start > 0 && start == buf.count {
            buf.removeAll(keepingCapacity: true)
            start = 0
        }
        if !bytes.isEmpty {
            buf.append(bytes)
        }
        if !fds.isEmpty {
            fdq.append(contentsOf: fds)
            if fdq.count > Wire.maxQueuedFDs {
                closeQueued()
                throw WireError.tooManyFDs
            }
        }
    }

    func next() throws -> WireMsg? {
        let avail = buf.count - start
        guard avail >= Wire.headerLen else { return nil }
        let base = buf.startIndex + start
        let type = readU32(at: base)
        let nfds = Int(readU32(at: base + 4))
        let len = Int(readU32(at: base + 8))
        guard len >= 0, len <= Wire.maxPayload, nfds >= 0, nfds <= Wire.maxFDs else {
            throw WireError.badHeader
        }
        guard avail >= Wire.headerLen + len else { return nil }
        guard nfds <= fdq.count else { throw WireError.missingFDs }

        let pStart = base + Wire.headerLen
        let payload = Data(buf[pStart..<(pStart + len)])
        start += Wire.headerLen + len

        let fds: [Int32]
        if nfds > 0 {
            fds = Array(fdq.prefix(nfds))
            fdq.removeFirst(nfds)
        } else {
            fds = []
        }

        if start == buf.count {
            buf.removeAll(keepingCapacity: buf.count <= 4 * (1 << 16))
            start = 0
        } else if start > (1 << 16) && buf.count - start < (1 << 16) {
            buf = Data(buf[(buf.startIndex + start)...])
            start = 0
        }
        return WireMsg(type: type, payload: payload, fds: fds)
    }

    func closeQueued() {
        for fd in fdq {
            Wire.closeQuietly(fd)
        }
        fdq.removeAll()
    }

    private func readU32(at index: Int) -> UInt32 {
        return (UInt32(buf[index]) << 24)
            | (UInt32(buf[index + 1]) << 16)
            | (UInt32(buf[index + 2]) << 8)
            | UInt32(buf[index + 3])
    }
}

/// Thread-safe Unix stream socket endpoint supporting SCM_RIGHTS fd passing.
///
/// FD & framer lifetime rules:
/// - `close()` marks the socket closed and calls nonblocking
///   `Darwin.shutdown(fd, SHUT_RDWR)` while holding `stateLock` (before any
///   last-reader/last-writer cleanup can close `fd`), preventing POSIX FD reuse
///   between unlock and shutdown while still waking blocked `recvmsg`/`send`.
/// - `close()` never calls `Darwin.close(fd)` while a reader or writer is
///   inside a syscall and never mutates `framer` while `readNext()` is active.
/// - The last active reader/writer (or `close()` itself when idle) closes `fd`
///   exactly once; `framer.closeQueued()` runs once when no reader is active.
final class WireSocket {
    typealias ShutdownFn = (Int32, Int32) -> Int32
    typealias CloseFn = (Int32) -> Int32

    private let stateLock = NSLock()
    private let writeLock = NSLock()
    private let shutdownFn: ShutdownFn
    private let closeFn: CloseFn
    private var fd: Int32
    private var closed = false
    private var activeReaders = 0
    private var activeWriters = 0
    private var framerClosed = false
    private let framer = WireFramer()
    private var readBuf = [UInt8](repeating: 0, count: 64 << 10)

    init(
        fd: Int32,
        shutdownFn: @escaping ShutdownFn = { Darwin.shutdown($0, $1) },
        closeFn: @escaping CloseFn = { Darwin.close($0) }
    ) {
        self.fd = fd
        self.shutdownFn = shutdownFn
        self.closeFn = closeFn
        var one: Int32 = 1
        _ = Darwin.setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &one, socklen_t(MemoryLayout<Int32>.size))
    }

    deinit {
        close()
    }

    static func makePair() throws -> (shell: WireSocket, browserFD: Int32) {
        var fds: [Int32] = [-1, -1]
        guard Darwin.socketpair(AF_UNIX, SOCK_STREAM, 0, &fds) == 0 else {
            throw WireError.ioError(errno)
        }
        var one: Int32 = 1
        _ = Darwin.setsockopt(fds[0], SOL_SOCKET, SO_NOSIGPIPE, &one, socklen_t(MemoryLayout<Int32>.size))
        _ = Darwin.setsockopt(fds[1], SOL_SOCKET, SO_NOSIGPIPE, &one, socklen_t(MemoryLayout<Int32>.size))
        return (WireSocket(fd: fds[0]), fds[1])
    }

    var isOpen: Bool {
        stateLock.lock()
        defer { stateLock.unlock() }
        return !closed && fd >= 0
    }

    func close() {
        var fdToClose: Int32 = -1
        var shouldCloseFramer = false

        stateLock.lock()
        if !closed {
            closed = true
            if fd >= 0 {
                // Nonblocking shutdown runs under stateLock before releasing
                // any last-reader/last-writer cleanup to close(fd), preventing
                // fd reuse between unlock and shutdown.
                _ = shutdownFn(fd, SHUT_RDWR)
            }
        }
        if closed && activeReaders == 0 && !framerClosed {
            framerClosed = true
            shouldCloseFramer = true
        }
        if closed && activeReaders == 0 && activeWriters == 0 && fd >= 0 {
            fdToClose = fd
            fd = -1
        }
        stateLock.unlock()

        if shouldCloseFramer {
            framer.closeQueued()
        }
        if fdToClose >= 0 {
            _ = closeFn(fdToClose)
        }
    }

    @discardableResult
    func send(type: UInt32, payload: Data = Data(), fds: [Int32] = []) -> Bool {
        guard payload.count <= Wire.maxPayload, fds.count <= Wire.maxFDs else {
            return false
        }
        var frame = Wire.header(type: type, nfds: fds.count, length: payload.count)
        frame.append(payload)

        writeLock.lock()
        defer { writeLock.unlock() }

        stateLock.lock()
        guard !closed, fd >= 0 else {
            stateLock.unlock()
            return false
        }
        let currentFD = fd
        activeWriters += 1
        stateLock.unlock()

        defer {
            var fdToClose: Int32 = -1
            stateLock.lock()
            activeWriters -= 1
            if closed && activeReaders == 0 && activeWriters == 0 && fd >= 0 {
                fdToClose = fd
                fd = -1
            }
            stateLock.unlock()
            if fdToClose >= 0 {
                _ = closeFn(fdToClose)
            }
        }

        return frame.withUnsafeBytes { rawBuf -> Bool in
            guard let basePtr = rawBuf.baseAddress else { return false }
            var sent = 0
            while sent < frame.count {
                let remaining = frame.count - sent
                let ptr = UnsafeMutableRawPointer(mutating: basePtr.advanced(by: sent))
                let n: ssize_t
                if sent == 0 && !fds.isEmpty {
                    n = sendWithFDs(fd: currentFD, ptr: ptr, len: remaining, fds: fds)
                } else {
                    n = Darwin.send(currentFD, ptr, remaining, 0)
                }
                if n < 0 {
                    if errno == EINTR { continue }
                    return false
                }
                if n == 0 { return false }
                sent += n
            }
            return true
        }
    }

    func readNext() throws -> WireMsg {
        stateLock.lock()
        guard !closed, fd >= 0 else {
            stateLock.unlock()
            throw WireError.closed
        }
        let currentFD = fd
        activeReaders += 1
        stateLock.unlock()

        defer {
            var fdToClose: Int32 = -1
            var shouldCloseFramer = false
            stateLock.lock()
            activeReaders -= 1
            if closed && activeReaders == 0 {
                if !framerClosed {
                    framerClosed = true
                    shouldCloseFramer = true
                }
                if activeWriters == 0 && fd >= 0 {
                    fdToClose = fd
                    fd = -1
                }
            }
            stateLock.unlock()
            if shouldCloseFramer {
                framer.closeQueued()
            }
            if fdToClose >= 0 {
                _ = closeFn(fdToClose)
            }
        }

        while true {
            stateLock.lock()
            let isClosed = closed
            stateLock.unlock()
            if isClosed { throw WireError.closed }

            if let msg = try framer.next() {
                return msg
            }

            let (n, fds, ctrunc) = recvWithFDs(fd: currentFD)
            if ctrunc {
                for f in fds { Wire.closeQuietly(f) }
                throw WireError.controlTruncated
            }
            if n < 0 {
                let err = errno
                for f in fds { Wire.closeQuietly(f) }
                if err == EINTR { continue }
                stateLock.lock()
                let wasClosed = closed
                stateLock.unlock()
                if wasClosed { throw WireError.closed }
                throw WireError.ioError(err)
            }
            if n == 0 && fds.isEmpty {
                throw WireError.closed
            }

            stateLock.lock()
            let closedNow = closed
            stateLock.unlock()
            if closedNow {
                for f in fds { Wire.closeQuietly(f) }
                throw WireError.closed
            }

            try framer.feed(bytes: Data(readBuf.prefix(n)), fds: fds)
        }
    }

    private func sendWithFDs(fd: Int32, ptr: UnsafeMutableRawPointer, len: Int, fds: [Int32]) -> ssize_t {
        let fdBytes = fds.count * MemoryLayout<Int32>.size
        let cmsgSpace = darwinCmsgSpace(fdBytes)
        var ctrl = [UInt8](repeating: 0, count: cmsgSpace)
        var iov = iovec(iov_base: ptr, iov_len: len)
        return ctrl.withUnsafeMutableBytes { ctrlBuf -> ssize_t in
            return withUnsafeMutablePointer(to: &iov) { iovPtr -> ssize_t in
                var msg = msghdr()
                msg.msg_iov = iovPtr
                msg.msg_iovlen = 1
                msg.msg_control = ctrlBuf.baseAddress
                msg.msg_controllen = socklen_t(cmsgSpace)

                let hdrPtr = ctrlBuf.baseAddress!.assumingMemoryBound(to: cmsghdr.self)
                hdrPtr.pointee.cmsg_len = socklen_t(darwinCmsgLen(fdBytes))
                hdrPtr.pointee.cmsg_level = SOL_SOCKET
                hdrPtr.pointee.cmsg_type = SCM_RIGHTS

                let dataPtr = ctrlBuf.baseAddress!.advanced(by: darwinCmsgDataOffset())
                fds.withUnsafeBytes { src in
                    if let srcBase = src.baseAddress {
                        dataPtr.copyMemory(from: srcBase, byteCount: fdBytes)
                    }
                }
                return Darwin.sendmsg(fd, &msg, 0)
            }
        }
    }

    private func recvWithFDs(fd: Int32) -> (Int, [Int32], Bool) {
        let cmsgSpace = darwinCmsgSpace(Wire.maxFDs * 2 * MemoryLayout<Int32>.size)
        var ctrl = [UInt8](repeating: 0, count: cmsgSpace)
        var receivedFDs: [Int32] = []
        var ctrunc = false
        let n: ssize_t = readBuf.withUnsafeMutableBytes { bufRaw -> ssize_t in
            return ctrl.withUnsafeMutableBytes { ctrlRaw -> ssize_t in
                var iov = iovec(iov_base: bufRaw.baseAddress, iov_len: bufRaw.count)
                return withUnsafeMutablePointer(to: &iov) { iovPtr -> ssize_t in
                    var msg = msghdr()
                    msg.msg_iov = iovPtr
                    msg.msg_iovlen = 1
                    msg.msg_control = ctrlRaw.baseAddress
                    msg.msg_controllen = socklen_t(cmsgSpace)

                    let r = Darwin.recvmsg(fd, &msg, 0)
                    if (msg.msg_flags & MSG_CTRUNC) != 0 {
                        ctrunc = true
                    }
                    if r >= 0 && msg.msg_controllen > 0, let base = ctrlRaw.baseAddress {
                        var pos = 0
                        let limit = Int(msg.msg_controllen)
                        let hdrAlign = MemoryLayout<cmsghdr>.size
                        while pos + hdrAlign <= limit {
                            let cmsg = base.advanced(by: pos).assumingMemoryBound(to: cmsghdr.self).pointee
                            let clen = Int(cmsg.cmsg_len)
                            if clen < hdrAlign || pos + clen > limit { break }
                            if cmsg.cmsg_level == SOL_SOCKET && cmsg.cmsg_type == SCM_RIGHTS {
                                let dataOff = pos + darwinCmsgDataOffset()
                                let dataLen = clen - darwinCmsgDataOffset()
                                let count = dataLen / MemoryLayout<Int32>.size
                                for i in 0..<count {
                                    var gotFD: Int32 = -1
                                    memcpy(&gotFD, base.advanced(by: dataOff + i * MemoryLayout<Int32>.size), MemoryLayout<Int32>.size)
                                    if gotFD >= 0 {
                                        receivedFDs.append(gotFD)
                                    }
                                }
                            }
                            let step = darwinCmsgAlign(clen)
                            if step <= 0 { break }
                            pos += step
                        }
                    }
                    return r
                }
            }
        }
        return (Int(n), receivedFDs, ctrunc)
    }

    // Darwin CMSG_* alignment helpers (Darwin aligns to sizeof(uint32_t) = 4).
    private func darwinCmsgAlign(_ len: Int) -> Int {
        let a = MemoryLayout<UInt32>.size
        return (len + a - 1) & ~(a - 1)
    }

    private func darwinCmsgDataOffset() -> Int {
        return darwinCmsgAlign(MemoryLayout<cmsghdr>.size)
    }

    private func darwinCmsgLen(_ len: Int) -> Int {
        return darwinCmsgDataOffset() + len
    }

    private func darwinCmsgSpace(_ len: Int) -> Int {
        return darwinCmsgDataOffset() + darwinCmsgAlign(len)
    }
}

/// Validation helpers for external URLs and open-URI schemes (mirrors Intents.java).
enum URLFilter {
    static let maxTextLen = 4096
    static let allowedOpenSchemes: Set<String> = ["mailto", "tel", "sms", "smsto", "http", "https", "maps"]

    /// Accepts absolute http(s) URLs with a host, no control chars, no credentials.
    static func validWebURL(_ raw: String?) -> String? {
        guard let raw = raw else { return nil }
        let s = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !s.isEmpty, s.utf8.count <= maxTextLen else { return nil }
        for b in s.utf8 {
            if b <= 0x20 || b == 0x7F { return nil }
        }
        let lower = s.lowercased()
        let rest: Substring
        if lower.hasPrefix("http://") {
            rest = s.dropFirst(7)
        } else if lower.hasPrefix("https://") {
            rest = s.dropFirst(8)
        } else {
            return nil
        }
        let authEnd = rest.firstIndex(where: { $0 == "/" || $0 == "?" || $0 == "#" }) ?? rest.endIndex
        let auth = rest[..<authEnd]
        if auth.isEmpty || auth.contains("@") || auth.contains("\\") {
            return nil
        }
        guard let url = URL(string: s), let host = url.host, !host.isEmpty else {
            return nil
        }
        return url.absoluteString
    }

    static func validExternalURI(_ raw: String) -> URL? {
        guard !raw.isEmpty, raw.utf8.count <= 8192 else { return nil }
        for b in raw.utf8 {
            if b < 0x20 || b == 0x7F { return nil }
        }
        guard let url = URL(string: raw),
              let scheme = url.scheme?.lowercased(),
              allowedOpenSchemes.contains(scheme) else {
            return nil
        }
        return url
    }
}

/// Selection-count guard for REQ_OPEN_FILES (matches Wire.maxFDs).
enum FilePickerLimits {
    static let maxFiles = Wire.maxFDs

    /// Returns a user-facing error message if `count` exceeds the protocol FD
    /// limit, or nil when all selected files can be sent without dropping.
    static func selectionLimitError(count: Int) -> String? {
        guard count > maxFiles else { return nil }
        return "You selected \(count) files, but at most \(maxFiles) can be chosen at once."
    }
}
