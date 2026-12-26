import Foundation
import UIKit
import Network
import os.log

/// Process-wide coordinator for the embedded Go browser: owns the Unix
/// socketpair, invokes OmbrineStart / OmbrineMemoryWarning / OmbrineSetMemLimit,
/// dispatches browser -> shell messages, and serves iOS platform APIs
/// (clipboard, Keychain, network reachability, locales, sharing, file picker).
final class Shell {
    static let shared = Shell()

    private let log = OSLog(subsystem: "org.ombrine.browser", category: "shell")
    private let stateLock = NSLock()
    private let bgQueue = DispatchQueue(label: "org.ombrine.browser.bg", qos: .userInitiated)
    private let netQueue = DispatchQueue(label: "org.ombrine.browser.net", qos: .utility)

    private var socket: WireSocket?
    private var started = false
    private var seq: UInt32 = 0
    private var lastConfig: Data?
    private var lifecycleState: UInt32?
    private var queuedIntents: [Data] = []
    private var lastResyncTime: TimeInterval = 0
    private var lastNetworkKey = ""
    private var pathMonitor: NWPathMonitor?
    private var localeObserver: NSObjectProtocol?

    private var _secure = false
    var secure: Bool {
        stateLock.lock()
        defer { stateLock.unlock() }
        return _secure
    }
    weak var viewController: BrowserViewController?

    lazy var presenter: Presenter = Presenter(
        ack: { [weak self] gen, buf in
            let enc = WireEnc(capacity: 8)
            enc.u32(gen).u32(buf)
            self?.send(type: Wire.sAck, payload: enc.done())
        },
        resync: { [weak self] in
            self?.requestResync()
        }
    )

    private init() {
        watchNetwork()
        localeObserver = NotificationCenter.default.addObserver(
            forName: NSLocale.currentLocaleDidChangeNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            self?.sendLocales()
        }
    }

    // MARK: - Startup & Memory Limits

    /// Computes the memory budget passed to Go (os_proc_available_memory minus
    /// a headroom margin so UIKit/CoreAnimation stay below iOS Jetsam limits).
    static func computeMemoryLimit() -> Int64 {
        let minLimit: Int64 = 96 << 20
        let maxLimit: Int64 = 2 << 30
        let avail = Int64(os_proc_available_memory())
        if avail > 0 {
            let margin = max(Int64(64 << 20), avail / 5)
            return max(minLimit, min(maxLimit, avail - margin))
        }
        // iOS Simulator returns 0 from os_proc_available_memory(); keep a
        // conservative mobile cap rather than exposing macOS host RAM.
        let host = Int64(min(ProcessInfo.processInfo.physicalMemory, UInt64(Int64.max)))
        return max(Int64(192 << 20), min(Int64(512 << 20), host / 8))
    }

    static func currentLocalesString() -> String {
        let langs = Locale.preferredLanguages.prefix(16)
        if langs.isEmpty { return "en" }
        return langs.joined(separator: ",")
    }

    func startIfNeeded(scale: Double) {
        stateLock.lock()
        if started {
            stateLock.unlock()
            return
        }
        started = true
        stateLock.unlock()

        let fm = FileManager.default
        guard let appSupport = fm.urls(for: .applicationSupportDirectory, in: .userDomainMask).first,
              let caches = fm.urls(for: .cachesDirectory, in: .userDomainMask).first else {
            showFatal("Could not locate app container directories.")
            return
        }
        let dataURL = appSupport.appendingPathComponent("Ombrine", isDirectory: true)
        let cacheURL = caches.appendingPathComponent("Ombrine", isDirectory: true)
        do {
            try fm.createDirectory(at: dataURL, withIntermediateDirectories: true)
            try fm.createDirectory(at: cacheURL, withIntermediateDirectories: true)
        } catch {
            showFatal("Failed to create app directories: \(error.localizedDescription)")
            return
        }

        let pair: (shell: WireSocket, browserFD: Int32)
        do {
            pair = try WireSocket.makePair()
        } catch {
            showFatal("Failed to create socketpair: \(error)")
            return
        }

        let lang = Self.currentLocalesString()
        let memLimit = Self.computeMemoryLimit()
        let clampedScale = scale > 0 ? scale : 1.0

        os_log("starting Ombrine (scale=%.2f memLimit=%lld MiB lang=%{public}@)",
               log: log, type: .info, clampedScale, memLimit >> 20, lang)

        let rc = ombrine_start_bridge(
            pair.browserFD,
            dataURL.path,
            cacheURL.path,
            lang,
            memLimit,
            clampedScale
        )
        if rc != 0 {
            pair.shell.close()
            Wire.closeQuietly(pair.browserFD)
            showFatal("OmbrineStart failed with code \(rc).")
            return
        }

        // Publish socket and send HELLO + any queued CONFIG / LIFECYCLE / INTENTs.
        let iosMajor = UInt32(max(0, ProcessInfo.processInfo.operatingSystemVersion.majorVersion))
        let hello = WireEnc(capacity: 24)
        hello.u32(Wire.version).u32(iosMajor).str("")

        stateLock.lock()
        self.socket = pair.shell
        let cfg = lastConfig
        let lc = lifecycleState
        let intents = queuedIntents
        queuedIntents.removeAll()
        stateLock.unlock()

        pair.shell.send(type: Wire.sHello, payload: hello.done())
        if let cfg = cfg {
            pair.shell.send(type: Wire.sConfig, payload: cfg)
        }
        if let lc = lc {
            let e = WireEnc(capacity: 4)
            e.u32(lc)
            pair.shell.send(type: Wire.sLifecycle, payload: e.done())
        }
        for it in intents {
            pair.shell.send(type: Wire.sIntent, payload: it)
        }

        let readerThread = Thread { [weak self] in
            self?.readLoop(pair.shell)
        }
        readerThread.name = "ombrine-wire-reader"
        readerThread.qualityOfService = .userInteractive
        readerThread.start()
    }

    func handleMemoryWarning() {
        os_log("received memory warning", log: log, type: .info)
        ombrine_memory_warning_bridge()
        updateMemoryLimit()
    }

    func updateMemoryLimit() {
        let limit = Self.computeMemoryLimit()
        ombrine_set_mem_limit_bridge(limit)
    }

    // MARK: - Outgoing Messages

    func nextSeq() -> UInt32 {
        stateLock.lock()
        seq &+= 1
        if seq == 0 { seq = 1 }
        let out = seq
        stateLock.unlock()
        return out
    }

    @discardableResult
    func send(type: UInt32, payload: Data = Data(), fds: [Int32] = []) -> Bool {
        stateLock.lock()
        let sock = socket
        stateLock.unlock()
        return sock?.send(type: type, payload: payload, fds: fds) ?? false
    }

    func sendConfig(_ payload: Data) {
        stateLock.lock()
        lastConfig = payload
        let sock = socket
        stateLock.unlock()
        _ = sock?.send(type: Wire.sConfig, payload: payload)
    }

    func sendBack() {
        send(type: Wire.sBack)
    }

    func sendIntent(kind: UInt32, text: String) {
        let enc = WireEnc(capacity: 12 + text.utf8.count)
        enc.u32(kind).str(text)
        let payload = enc.done()
        stateLock.lock()
        if let sock = socket {
            stateLock.unlock()
            _ = sock.send(type: Wire.sIntent, payload: payload)
        } else {
            if queuedIntents.count < 16 {
                queuedIntents.append(payload)
            }
            stateLock.unlock()
        }
    }

    func sendLocales() {
        let enc = WireEnc(capacity: 64)
        enc.str(Self.currentLocalesString())
        send(type: Wire.sLocales, payload: enc.done())
    }

    // MARK: - Lifecycle

    func willEnterForeground() {
        presenter.resumeFromBackground()
        updateMemoryLimit()
        sendLifecycle(Wire.lifecycleStarted)
        DispatchQueue.main.async { [weak self] in
            self?.viewController?.setPrivacyCurtainVisible(false)
        }
    }

    func didBecomeActive() {
        presenter.resumeFromBackground()
        sendLifecycle(Wire.lifecycleResumed)
        DispatchQueue.main.async { [weak self] in
            self?.viewController?.setPrivacyCurtainVisible(false)
        }
    }

    func willResignActive() {
        viewController?.browserView.keyboardCovered()
        sendLifecycle(Wire.lifecyclePaused)
        if secure {
            DispatchQueue.main.async { [weak self] in
                self?.viewController?.setPrivacyCurtainVisible(true)
            }
        }
    }

    func didEnterBackground() {
        var bgTask: UIBackgroundTaskIdentifier = .invalid
        let endTask: () -> Void = {
            if bgTask != .invalid {
                UIApplication.shared.endBackgroundTask(bgTask)
                bgTask = .invalid
            }
        }
        bgTask = UIApplication.shared.beginBackgroundTask(withName: "ombrine-flush") {
            endTask()
        }
        // Snapshot/detach any zero-copy frame buffer before suspending so the
        // App Switcher snapshot never references mmap memory and Go has all
        // buffers free.
        let isSecure = secure
        presenter.detachForBackground(clear: isSecure)
        if isSecure {
            viewController?.setPrivacyCurtainVisible(true)
        }
        sendLifecycle(Wire.lifecycleStopped)

        // Allow a short window for Go to flush profile state before ending the
        // background task assertion (on main queue to stay serialized with the
        // expiration handler).
        DispatchQueue.main.asyncAfter(deadline: .now() + 1.0) {
            endTask()
        }
    }

    func terminate() {
        presenter.detachForBackground(clear: true)
        sendLifecycle(Wire.lifecycleStopped)
        stateLock.lock()
        let sock = socket
        socket = nil
        stateLock.unlock()
        sock?.close()
    }

    private func sendLifecycle(_ state: UInt32) {
        stateLock.lock()
        lifecycleState = state
        let sock = socket
        stateLock.unlock()
        let enc = WireEnc(capacity: 4)
        enc.u32(state)
        _ = sock?.send(type: Wire.sLifecycle, payload: enc.done())
    }

    private func requestResync() {
        let now = ProcessInfo.processInfo.systemUptime
        stateLock.lock()
        if now - lastResyncTime < 0.25 {
            stateLock.unlock()
            return
        }
        lastResyncTime = now
        stateLock.unlock()
        DispatchQueue.main.async { [weak self] in
            self?.viewController?.sendCurrentConfig()
        }
    }

    // MARK: - Socket Reader & Dispatch

    private func readLoop(_ sock: WireSocket) {
        defer {
            presenter.reset()
            stateLock.lock()
            if self.socket === sock {
                self.socket = nil
            }
            stateLock.unlock()
            sock.close()
        }
        while true {
            let msg: WireMsg
            do {
                msg = try sock.readNext()
            } catch {
                os_log("wire reader ended: %{public}@", log: log, type: .info, String(describing: error))
                return
            }
            var remainingFDs = msg.fds
            do {
                try dispatch(msg, fds: &remainingFDs)
            } catch {
                os_log("ignored malformed message %u: %{public}@", log: log, type: .error, msg.type, String(describing: error))
            }
            for fd in remainingFDs { Wire.closeQuietly(fd) }
        }
    }

    private func dispatch(_ msg: WireMsg, fds: inout [Int32]) throws {
        var d = WireDec(msg.payload)
        switch msg.type {
        case Wire.gHello:
            let proto = try d.u32()
            let pid = try d.u32()
            os_log("browser connected (protocol=%u pid=%u)", log: log, type: .info, proto, pid)

        case Wire.gBuffers:
            let set = try BufferSet.parse(msg.payload)
            presenter.updateBuffers(set)

        case Wire.gFrame:
            let gen = try d.u32()
            let buf = Int(try d.u32())
            _ = try d.i32() // x0
            _ = try d.i32() // y0
            _ = try d.i32() // x1
            _ = try d.i32() // y1
            _ = try d.u32() // seq
            presenter.present(gen: gen, buf: buf)

        case Wire.gTitle:
            let title = try d.str(max: 4096)
            DispatchQueue.main.async { [weak self] in
                self?.viewController?.setBrowserTitle(title)
            }

        case Wire.gTextInput:
            let st = try TextState.decode(from: &d)
            DispatchQueue.main.async { [weak self] in
                self?.viewController?.browserView.applyTextState(st)
            }

        case Wire.gLoginHint:
            let hint = try LoginHint.decode(from: &d)
            DispatchQueue.main.async { [weak self] in
                self?.viewController?.browserView.applyLoginHint(hint)
            }

        case Wire.gClipSet:
            let text = try d.str(max: Wire.maxPayload)
            DispatchQueue.main.async {
                UIPasteboard.general.string = text
            }

        case Wire.gRequest:
            let req = try d.u32()
            let kind = try d.u32()
            let flags = try d.u32()
            let n = Int(try d.u32())
            guard n >= 0, n <= 64 else {
                throw WireError.invalidLength(n)
            }
            var rawItems: [Data] = []
            rawItems.reserveCapacity(n)
            for _ in 0..<n {
                rawItems.append(try d.bytes(max: Wire.maxPayload))
            }
            let handoffFDs = fds
            fds.removeAll()
            handleRequest(req: req, kind: kind, flags: flags, rawItems: rawItems, fds: handoffFDs)

        case Wire.gOpenURI:
            let raw = try d.str(max: 8192)
            if let url = URLFilter.validExternalURI(raw) {
                DispatchQueue.main.async {
                    UIApplication.shared.open(url, options: [:], completionHandler: nil)
                }
            }

        case Wire.gShare:
            let title = try d.str(max: 4096)
            let text = try d.str(max: Wire.maxPayload)
            DispatchQueue.main.async { [weak self] in
                self?.viewController?.presentShareSheet(title: title, text: text)
            }

        case Wire.gNotify:
            let id = try d.u32()
            // System notifications are deferred in v1: report failed so Go falls back to toast.
            let enc = WireEnc(capacity: 8)
            enc.u32(id).u32(3)
            send(type: Wire.sNotifyEvent, payload: enc.done())

        case Wire.gNotifyDone:
            break

        case Wire.gFullscreen:
            let on = (try d.u32()) != 0
            DispatchQueue.main.async { [weak self] in
                self?.viewController?.setBrowserFullscreen(on)
            }

        case Wire.gLog:
            let line = try d.str(max: Wire.maxPayload)
            os_log("go: %{public}@", log: log, type: .info, line)

        case Wire.gHaptic:
            DispatchQueue.main.async {
                let gen = UIImpactFeedbackGenerator(style: .medium)
                gen.impactOccurred()
            }

        case Wire.gSecure:
            let on = (try d.u32()) != 0
            stateLock.lock()
            _secure = on
            stateLock.unlock()
            DispatchQueue.main.async { [weak self] in
                guard let self = self else { return }
                self.viewController?.setSecure(on)
                if on && self.presenter.isBackgrounded {
                    self.presenter.detachForBackground(clear: true)
                    self.viewController?.setPrivacyCurtainVisible(true)
                }
            }

        case Wire.gMoveToBack, Wire.gOpenFile, Wire.gVideoLayers:
            break

        default:
            break
        }
    }

    // MARK: - Requests & Replies

    func reply(req: UInt32, status: UInt32, items: [String] = [], fds: [Int32] = []) {
        let enc = WireEnc(capacity: 32)
        enc.u32(req).u32(status).u32(UInt32(items.count))
        for item in items {
            enc.str(item)
        }
        send(type: Wire.sReply, payload: enc.done(), fds: fds)
    }

    func replyBytes(req: UInt32, item: Data) {
        let enc = WireEnc(capacity: 16 + item.count)
        enc.u32(req).u32(Wire.replyOK).u32(1).bytes(item)
        send(type: Wire.sReply, payload: enc.done())
    }

    func replyError(req: UInt32, status: UInt32, message: String? = nil) {
        reply(req: req, status: status, items: message.map { [$0] } ?? [])
    }

    private func handleRequest(req: UInt32, kind: UInt32, flags: UInt32, rawItems: [Data], fds: [Int32]) {
        for fd in fds { Wire.closeQuietly(fd) }

        switch kind {
        case Wire.reqClipboard:
            DispatchQueue.main.async { [weak self] in
                let text = UIPasteboard.general.string ?? ""
                self?.reply(req: req, status: Wire.replyOK, items: [text])
            }

        case Wire.reqProtect, Wire.reqUnprotect:
            guard rawItems.count == 2 else {
                replyError(req: req, status: Wire.replyError, message: "bad keychain request")
                return
            }
            let id = String(decoding: rawItems[0], as: UTF8.self)
            let payload = rawItems[1]
            let isProtect = (kind == Wire.reqProtect)
            bgQueue.async { [weak self] in
                do {
                    let result = isProtect
                        ? try KeychainVault.protect(id: id, keyData: payload)
                        : try KeychainVault.unprotect(id: id, blob: payload)
                    self?.replyBytes(req: req, item: result)
                } catch KeychainVault.VaultError.notFound {
                    self?.replyError(req: req, status: Wire.replyNotFound)
                } catch {
                    self?.replyError(req: req, status: Wire.replyError, message: String(describing: error))
                }
            }

        case Wire.reqOpenFiles:
            let mimes = rawItems.map { String(decoding: $0, as: UTF8.self) }
            let multiple = (flags & 1) != 0
            DispatchQueue.main.async { [weak self] in
                guard let vc = self?.viewController else {
                    self?.replyError(req: req, status: Wire.replyError, message: "no window")
                    return
                }
                vc.presentFilePicker(req: req, multiple: multiple, mimeTypes: mimes)
            }

        default:
            replyError(req: req, status: Wire.replyNotFound, message: "unsupported on iOS")
        }
    }

    // MARK: - Network Path Monitoring

    private func watchNetwork() {
        let monitor = NWPathMonitor()
        monitor.pathUpdateHandler = { [weak self] path in
            guard let self = self else { return }
            let metered: UInt32 = path.isExpensive ? 1 : 0
            let key = "\(path.status)|\(metered)|\(path.availableInterfaces.map(\.name).joined(separator: ","))"
            self.stateLock.lock()
            let changed = (key != self.lastNetworkKey)
            self.lastNetworkKey = key
            self.stateLock.unlock()
            guard changed else { return }
            // Empty dns/privateDns leaves Go using iOS's native mDNSResponder
            // while notifying netload to drop stale idle pools on path changes.
            let enc = WireEnc(capacity: 24)
            enc.str("").str("off").u32(metered)
            self.send(type: Wire.sNetwork, payload: enc.done())
        }
        monitor.start(queue: netQueue)
        pathMonitor = monitor
    }

    private func showFatal(_ message: String) {
        os_log("%{public}@", log: log, type: .fault, message)
        DispatchQueue.main.async { [weak self] in
            self?.viewController?.showFatalError(message)
        }
    }
}
