import Foundation
import CoreGraphics
#if canImport(QuartzCore)
import QuartzCore
#endif

/// Validated description of one generation of mmap-backed frame buffers sent by
/// Go in BUFFERS (type 102, nfds == 0 on iOS).
struct BufferSet: Equatable {
    struct Entry: Equatable {
        let addr: UInt64
        let size: UInt64
    }

    static let maxBuffers = 4
    static let maxBufferSize: UInt64 = 512 << 20 // 512 MiB

    let width: Int
    let height: Int
    let stride: Int
    let gen: UInt32
    let entries: [Entry]

    /// Parses an iOS BUFFERS payload (nfds == 0).
    /// Canonical format:
    ///   w i32, h i32, stride i32, gen u32, nbuf u32, totalSize i32,
    ///   then nbuf * { addr u64, bufSize u64 } (big-endian).
    /// Also tolerates u32 per-buffer size (24 + 12*nbuf) or omitted totalSize
    /// (20 + 16*nbuf) if needed while checking all size and overflow bounds.
    static func parse(_ payload: Data) throws -> BufferSet {
        var d = WireDec(payload)
        let w = try d.i32()
        let h = try d.i32()
        let stride = try d.i32()
        let gen = try d.u32()
        let nbuf = Int(try d.u32())

        guard w > 0, h > 0, w <= Wire.maxDim, h <= Wire.maxDim,
              Int64(w) * Int64(h) <= Wire.maxPixels,
              stride >= w * 4, stride <= Wire.maxDim * 4,
              nbuf >= 1, nbuf <= maxBuffers else {
            throw WireError.badHeader
        }

        let frameBytes = UInt64(h) * UInt64(stride)
        let rem = d.remaining
        var entries: [Entry] = []
        entries.reserveCapacity(nbuf)

        if rem == 4 + nbuf * 16 {
            // Canonical: totalSize i32 + nbuf * (addr u64, size u64)
            let totalSize = try d.i32()
            guard totalSize > 0, UInt64(totalSize) <= maxBufferSize * UInt64(nbuf) else {
                throw WireError.badHeader
            }
            for _ in 0..<nbuf {
                let addr = try d.u64()
                let size = try d.u64()
                guard addr != 0, size >= frameBytes, size <= maxBufferSize else {
                    throw WireError.badHeader
                }
                entries.append(Entry(addr: addr, size: size))
            }
        } else if rem == 4 + nbuf * 12 {
            // Variant: totalSize i32 + nbuf * (addr u64, size u32)
            let totalSize = try d.i32()
            guard totalSize > 0 else { throw WireError.badHeader }
            for _ in 0..<nbuf {
                let addr = try d.u64()
                let size = UInt64(try d.u32())
                guard addr != 0, size >= frameBytes, size <= maxBufferSize else {
                    throw WireError.badHeader
                }
                entries.append(Entry(addr: addr, size: size))
            }
        } else if rem == nbuf * 16 {
            // Variant: no aggregate totalSize, nbuf * (addr u64, size u64)
            for _ in 0..<nbuf {
                let addr = try d.u64()
                let size = try d.u64()
                guard addr != 0, size >= frameBytes, size <= maxBufferSize else {
                    throw WireError.badHeader
                }
                entries.append(Entry(addr: addr, size: size))
            }
        } else {
            throw WireError.badHeader
        }

        return BufferSet(width: w, height: h, stride: stride, gen: gen, entries: entries)
    }
}

#if canImport(QuartzCore)
/// Presents Go's mmap-backed RGBA premultiplied frame buffers onto a CALayer.
///
/// Zero-copy & memory-safety contract:
/// - Go allocates frame buffers outside the Go heap (mmap MAP_PRIVATE|MAP_ANON)
///   and unmaps retired generations with `rg.gen < ackGen` only when the shell
///   sends `ACK(ackGen, _)` during a live connection. On disconnect, Go leaves
///   remaining mappings in place (bounded across reconnects) so any in-flight
///   Swift copy, queued FRAME, or CoreAnimation layer retaining a zero-copy
///   `CGImage` cannot fault on unmapped memory.
/// - All mutable presentation state is serialized on the main thread via
///   `renderSync`, eliminating races between `present()`, `updateBuffers()`,
///   `attach()`, `detachForResize()`, `detachForBackground()`, and `reset()`.
/// - Steady-state frames (`nbuf >= 2`, matching viewport, foreground) wrap Go's
///   mmap pointer in a zero-copy `CGDataProvider`/`CGImage` paired with a
///   `ZeroCopyLeaseToken`. `Presenter` never sends `ACK(g, b)` while a live
///   lease exists for `(g, b)`, and never sends `ACK(g, _)` for any `g` while a
///   live lease exists for any older generation `< g`, so Go cannot overwrite
///   or `munmap` memory that Swift, UIKit, or CoreAnimation still references.
/// - On generation changes (`updateBuffers`), viewport resizes (`attach` /
///   `detachForResize`), backgrounding (`detachForBackground`), the first frame
///   of a generation, single-buffer fallback, or any error/size-mismatch path,
///   any held zero-copy buffer is detached into an owned `Data`-backed `CGImage`
///   (or cleared on privacy wipe / copy failure) and flushed before ACKing.
final class Presenter {
    private struct HeldFrame {
        let gen: UInt32
        let buf: Int
        let set: BufferSet
    }

    private struct BufferKey: Hashable {
        let gen: UInt32
        let buf: Int
    }

    private final class ZeroCopyLeaseToken {
        weak var presenter: Presenter?
        let key: BufferKey
        private let lock = NSLock()
        private var released = false

        init(presenter: Presenter, key: BufferKey) {
            self.presenter = presenter
            self.key = key
        }

        func release() {
            lock.lock()
            if released {
                lock.unlock()
                return
            }
            released = true
            lock.unlock()
            presenter?.decrementLeaseAndFlush(key)
        }
    }

    // Serializes all layer and presentation state transitions (main thread in
    // production; injectable serial executor for host unit tests).
    private let renderSync: (@escaping () -> Void) -> Void

    // Leaf lock protecting zero-copy CGDataProvider leases and deferred ACKs.
    // Never held across renderSync, CATransaction, or ackHandler.
    private let leaseLock = NSLock()
    private var liveLeases: [BufferKey: Int] = [:]
    private var pendingAcks: [(gen: UInt32, buf: UInt32)] = []

    // State accessed exclusively inside renderSync:
    private weak var layer: CALayer?
    private var layerScale: CGFloat = 1
    private var expectedW: Int = 0
    private var expectedH: Int = 0
    private var currentSet: BufferSet?
    private var genDisplayedOnce = false
    private var held: HeldFrame?
    private var backgrounded = false
    private var clearedForPrivacy = false
    private var _framesPresented: Int = 0

    private let colorSpace = CGColorSpaceCreateDeviceRGB()
    // Go's image.RGBA is premultiplied R, G, B, A bytes in memory order.
    private let bitmapInfo = CGBitmapInfo(rawValue: CGImageAlphaInfo.premultipliedLast.rawValue | CGBitmapInfo.byteOrder32Big.rawValue)

    private let ackHandler: (UInt32, UInt32) -> Void
    private let resyncHandler: () -> Void

    var framesPresented: Int {
        var count = 0
        renderSync { count = self._framesPresented }
        return count
    }

    var isBackgrounded: Bool {
        var bg = false
        renderSync { bg = self.backgrounded }
        return bg
    }

    var liveLeaseCount: Int {
        leaseLock.lock()
        defer { leaseLock.unlock() }
        return liveLeases.values.reduce(0, +)
    }

    init(
        ack: @escaping (UInt32, UInt32) -> Void,
        resync: @escaping () -> Void,
        renderSync: ((@escaping () -> Void) -> Void)? = nil
    ) {
        self.ackHandler = ack
        self.resyncHandler = resync
        self.renderSync = renderSync ?? { work in
            if Thread.isMainThread {
                work()
            } else {
                DispatchQueue.main.sync(execute: work)
            }
        }
    }

    func attach(layer: CALayer, widthPx: Int, heightPx: Int, scale: CGFloat) {
        var ackToSend: (UInt32, UInt32)?
        renderSync {
            let layerChanged = (self.layer !== layer)
            let sizeChanged = (widthPx > 0 && heightPx > 0 && (self.expectedW != widthPx || self.expectedH != heightPx))
            if (layerChanged || sizeChanged), self.held != nil {
                ackToSend = self.detachHeldLocked(clear: false)
            }
            self.layer = layer
            self.expectedW = widthPx
            self.expectedH = heightPx
            self.layerScale = max(1, scale)
        }
        if let ack = ackToSend {
            enqueueOrFlushAck(gen: ack.0, buf: ack.1)
        }
    }

    func updateBuffers(_ set: BufferSet) {
        var ackToSend: (UInt32, UInt32)?
        renderSync {
            if self.held != nil {
                ackToSend = self.detachHeldLocked(clear: false)
            }
            self.currentSet = set
            self.genDisplayedOnce = false
        }
        if let ack = ackToSend {
            enqueueOrFlushAck(gen: ack.0, buf: ack.1)
        }
    }

    /// Snapshots any zero-copy displayed frame onto owned memory before a
    /// rotation or resize animation starts.
    func detachForResize() {
        var ackToSend: (UInt32, UInt32)?
        renderSync {
            if self.held != nil {
                ackToSend = self.detachHeldLocked(clear: false)
            }
        }
        if let ack = ackToSend {
            enqueueOrFlushAck(gen: ack.0, buf: ack.1)
        }
    }

    /// Presents buffer `buf` of generation `gen` and emits the appropriate ACK(s).
    /// Always called on the socket reader thread.
    func present(gen: UInt32, buf: Int) {
        var acks: [(UInt32, UInt32)] = []
        var needsResync = false
        let safeBuf = UInt32(max(0, buf))

        renderSync {
            // While backgrounded, preserve the detached App Switcher snapshot
            // or private-tab wipe and never touch mmap pointers (also safe if
            // terminate() closes the socket while a frame is in flight).
            if self.backgrounded {
                if let h = self.held, h.gen != gen {
                    if let detached = self.detachHeldLocked(clear: self.clearedForPrivacy) {
                        acks.append(detached)
                    }
                }
                acks.append((gen, safeBuf))
                return
            }

            guard let set = self.currentSet,
                  set.gen == gen,
                  buf >= 0,
                  buf < set.entries.count,
                  let targetLayer = self.layer else {
                // Stale generation, invalid index, or no layer: detach any held
                // buffer from another generation before ACKing `gen` so Go's
                // onAck(gen) cannot unmap a generation still referenced by CA.
                if let h = self.held, h.gen != gen {
                    if let detached = self.detachHeldLocked(clear: false) {
                        acks.append(detached)
                    }
                }
                acks.append((gen, safeBuf))
                return
            }

            let firstOfGen = !self.genDisplayedOnce
            let sizeMismatch = (self.expectedW > 0 && self.expectedH > 0
                && (set.width != self.expectedW || set.height != self.expectedH))
            if sizeMismatch {
                // Viewport resized while frame was in flight; still display if
                // no frame has been shown yet, and trigger CONFIG resync.
                needsResync = true
                if !firstOfGen {
                    if let h = self.held, h.gen != gen {
                        if let detached = self.detachHeldLocked(clear: false) {
                            acks.append(detached)
                        }
                    }
                    acks.append((gen, safeBuf))
                    return
                }
            }

            let entry = set.entries[buf]
            let frameBytes = set.height * set.stride
            guard let rawPtr = UnsafeRawPointer(bitPattern: UInt(entry.addr)),
                  entry.size >= UInt64(frameBytes) else {
                if let h = self.held, h.gen != gen {
                    if let detached = self.detachHeldLocked(clear: false) {
                        acks.append(detached)
                    }
                }
                acks.append((gen, safeBuf))
                return
            }

            // Copy when in doubt: first frame of a generation, single-buffer
            // fallback, viewport size mismatch, or unexpected reuse of the
            // currently held buffer slot.
            let sameAsHeld = (self.held?.gen == gen && self.held?.buf == buf)
            let useCopy = firstOfGen || set.entries.count < 2 || sizeMismatch || sameAsHeld
            let cgImage: CGImage?
            if useCopy {
                let copied = Data(bytes: rawPtr, count: frameBytes)
                cgImage = self.makeCopiedCGImage(
                    data: copied,
                    width: set.width,
                    height: set.height,
                    stride: set.stride
                )
            } else {
                cgImage = self.makeZeroCopyCGImage(
                    gen: gen,
                    buf: buf,
                    ptr: rawPtr,
                    byteCount: frameBytes,
                    width: set.width,
                    height: set.height,
                    stride: set.stride
                )
            }

            guard let img = cgImage else {
                if let h = self.held, h.gen != gen {
                    if let detached = self.detachHeldLocked(clear: false) {
                        acks.append(detached)
                    }
                }
                acks.append((gen, safeBuf))
                return
            }

            let prevHeld = self.held
            CATransaction.begin()
            CATransaction.setDisableActions(true)
            targetLayer.contentsScale = self.layerScale
            targetLayer.contents = img
            CATransaction.commit()
            CATransaction.flush()

            self._framesPresented += 1
            self.genDisplayedOnce = true
            self.held = useCopy ? nil : HeldFrame(gen: gen, buf: buf, set: set)

            if let prev = prevHeld {
                acks.append((prev.gen, UInt32(prev.buf)))
            }
            if useCopy {
                acks.append((gen, safeBuf))
            }
        }

        if needsResync {
            resyncHandler()
        }
        for ack in acks {
            enqueueOrFlushAck(gen: ack.0, buf: ack.1)
        }
    }

    /// Snapshots any zero-copy displayed frame onto owned memory (or clears if
    /// `clear` is true) and ACKs the held buffer before entering background.
    func detachForBackground(clear: Bool) {
        var ackToSend: (UInt32, UInt32)?
        renderSync {
            self.backgrounded = true
            if clear {
                self.clearedForPrivacy = true
            }
            ackToSend = self.detachHeldLocked(clear: clear)
        }
        if let ack = ackToSend {
            enqueueOrFlushAck(gen: ack.0, buf: ack.1)
        }
    }

    /// Re-enables layer presentation when returning from background.
    func resumeFromBackground() {
        renderSync {
            self.backgrounded = false
            self.clearedForPrivacy = false
        }
    }

    func reset() {
        renderSync {
            self.held = nil
            self.currentSet = nil
            self.genDisplayedOnce = false
            self.backgrounded = false
            self.clearedForPrivacy = false
            if let targetLayer = self.layer {
                CATransaction.begin()
                CATransaction.setDisableActions(true)
                targetLayer.contents = nil
                CATransaction.commit()
                CATransaction.flush()
            }
        }
        leaseLock.lock()
        pendingAcks.removeAll()
        leaseLock.unlock()
    }

    // Must only be called inside renderSync.
    private func detachHeldLocked(clear: Bool) -> (UInt32, UInt32)? {
        let prev = held
        held = nil

        let mustClear = clear || clearedForPrivacy
        var snapshot: CGImage?
        if !mustClear, let h = prev, h.buf >= 0, h.buf < h.set.entries.count {
            let entry = h.set.entries[h.buf]
            let frameBytes = h.set.height * h.set.stride
            if let ptr = UnsafeRawPointer(bitPattern: UInt(entry.addr)),
               entry.size >= UInt64(frameBytes) {
                let copied = Data(bytes: ptr, count: frameBytes)
                snapshot = makeCopiedCGImage(
                    data: copied,
                    width: h.set.width,
                    height: h.set.height,
                    stride: h.set.stride
                )
            }
        }

        if let targetLayer = layer, mustClear || prev != nil {
            CATransaction.begin()
            CATransaction.setDisableActions(true)
            targetLayer.contentsScale = layerScale
            if mustClear {
                targetLayer.contents = nil
            } else if let snap = snapshot {
                targetLayer.contents = snap
            } else {
                // Never leave layer.contents pointing at an mmap buffer after
                // detaching it if creating a copied snapshot failed.
                targetLayer.contents = nil
            }
            CATransaction.commit()
            CATransaction.flush()
        }

        if let h = prev {
            return (h.gen, UInt32(h.buf))
        }
        return nil
    }

    private func incrementLease(_ key: BufferKey) {
        leaseLock.lock()
        liveLeases[key, default: 0] += 1
        leaseLock.unlock()
    }

    private func decrementLeaseAndFlush(_ key: BufferKey) {
        var ready: [(gen: UInt32, buf: UInt32)] = []
        leaseLock.lock()
        if let count = liveLeases[key] {
            if count <= 1 {
                liveLeases.removeValue(forKey: key)
            } else {
                liveLeases[key] = count - 1
            }
        }
        ready = drainReadyAcksLocked()
        leaseLock.unlock()
        for item in ready {
            ackHandler(item.gen, item.buf)
        }
    }

    private func enqueueOrFlushAck(gen: UInt32, buf: UInt32) {
        var ready: [(gen: UInt32, buf: UInt32)] = []
        leaseLock.lock()
        pendingAcks.append((gen: gen, buf: buf))
        ready = drainReadyAcksLocked()
        leaseLock.unlock()
        for item in ready {
            ackHandler(item.gen, item.buf)
        }
    }

    private func drainReadyAcksLocked() -> [(gen: UInt32, buf: UInt32)] {
        guard !pendingAcks.isEmpty else { return [] }
        var ready: [(gen: UInt32, buf: UInt32)] = []
        var kept: [(gen: UInt32, buf: UInt32)] = []
        kept.reserveCapacity(pendingAcks.count)
        for item in pendingAcks {
            let key = BufferKey(gen: item.gen, buf: Int(item.buf))
            let blockedBySelf = (liveLeases[key] ?? 0) > 0
            let blockedByOlderGen = liveLeases.keys.contains { $0.gen < item.gen }
            if !blockedBySelf && !blockedByOlderGen {
                ready.append(item)
            } else {
                kept.append(item)
            }
        }
        pendingAcks = kept
        return ready
    }

    private func makeZeroCopyCGImage(
        gen: UInt32,
        buf: Int,
        ptr: UnsafeRawPointer,
        byteCount: Int,
        width: Int,
        height: Int,
        stride: Int
    ) -> CGImage? {
        let key = BufferKey(gen: gen, buf: buf)
        let token = ZeroCopyLeaseToken(presenter: self, key: key)
        incrementLease(key)
        let rawInfo = Unmanaged.passRetained(token).toOpaque()
        guard let provider = CGDataProvider(
            dataInfo: rawInfo,
            data: ptr,
            size: byteCount,
            releaseData: { info, _, _ in
                guard let info = info else { return }
                let releasedToken = Unmanaged<ZeroCopyLeaseToken>.fromOpaque(info).takeRetainedValue()
                releasedToken.release()
            }
        ) else {
            Unmanaged<ZeroCopyLeaseToken>.fromOpaque(rawInfo).release()
            decrementLeaseAndFlush(key)
            return nil
        }
        return CGImage(
            width: width,
            height: height,
            bitsPerComponent: 8,
            bitsPerPixel: 32,
            bytesPerRow: stride,
            space: colorSpace,
            bitmapInfo: bitmapInfo,
            provider: provider,
            decode: nil,
            shouldInterpolate: false,
            intent: .defaultIntent
        )
    }

    private func makeCopiedCGImage(data: Data, width: Int, height: Int, stride: Int) -> CGImage? {
        guard let provider = CGDataProvider(data: data as CFData) else {
            return nil
        }
        return CGImage(
            width: width,
            height: height,
            bitsPerComponent: 8,
            bitsPerPixel: 32,
            bytesPerRow: stride,
            space: colorSpace,
            bitmapInfo: bitmapInfo,
            provider: provider,
            decode: nil,
            shouldInterpolate: false,
            intent: .defaultIntent
        )
    }
}
#endif
