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
///   and unmaps old buffers only once the shell ACKs a frame from the new gen.
/// - On the FIRST frame of a new generation (or when nbuf == 1), we make a
///   single Data-backed CGImage copy, flush layer.contents, drop any held
///   buffer from the previous gen, and ACK immediately so Go unmaps the old
///   generation promptly without leaving layer.contents pointing at unmapped
///   memory.
/// - On every subsequent frame of the same generation (nbuf >= 2), we wrap the
///   mmap pointer in a zero-copy CGDataProvider/CGImage, replace layer.contents
///   and flush, then ACK the *previously* held buffer. Thus Go never writes to
///   a buffer while CALayer references it, and steady-state frames do zero CPU
///   copies.
final class Presenter {
    private let lock = NSLock()
    private weak var layer: CALayer?
    private var layerScale: CGFloat = 1
    private var expectedW: Int = 0
    private var expectedH: Int = 0

    private var currentSet: BufferSet?
    private var genDisplayedOnce = false
    private var held: (gen: UInt32, buf: Int)?

    private let colorSpace = CGColorSpaceCreateDeviceRGB()
    // Go's image.RGBA is premultiplied R, G, B, A bytes in memory order.
    private let bitmapInfo = CGBitmapInfo(rawValue: CGImageAlphaInfo.premultipliedLast.rawValue | CGBitmapInfo.byteOrder32Big.rawValue)

    private var ackHandler: (UInt32, UInt32) -> Void
    private var resyncHandler: () -> Void
    private(set) var framesPresented: Int = 0

    init(ack: @escaping (UInt32, UInt32) -> Void, resync: @escaping () -> Void) {
        self.ackHandler = ack
        self.resyncHandler = resync
    }

    func attach(layer: CALayer, widthPx: Int, heightPx: Int, scale: CGFloat) {
        lock.lock()
        self.layer = layer
        self.expectedW = widthPx
        self.expectedH = heightPx
        self.layerScale = max(1, scale)
        lock.unlock()
    }

    func updateBuffers(_ set: BufferSet) {
        lock.lock()
        self.currentSet = set
        self.genDisplayedOnce = false
        lock.unlock()
    }

    /// Presents buffer `buf` of generation `gen` and emits the appropriate ACK(s).
    /// Always called on the socket reader thread.
    func present(gen: UInt32, buf: Int) {
        lock.lock()
        let set = currentSet
        let targetLayer = layer
        let expW = expectedW
        let expH = expectedH
        let scale = layerScale
        let firstOfGen = !genDisplayedOnce
        let prevHeld = held
        lock.unlock()

        guard let set = set, set.gen == gen, buf >= 0, buf < set.entries.count, let targetLayer = targetLayer else {
            // Stale generation, invalid index, or no layer: must still ACK.
            ackHandler(gen, UInt32(max(0, buf)))
            return
        }

        if expW > 0 && expH > 0 && (set.width != expW || set.height != expH) {
            // Viewport resized while frame was in flight; still display if no
            // frame has been shown yet, and trigger CONFIG resync.
            resyncHandler()
            if !firstOfGen {
                ackHandler(gen, UInt32(buf))
                return
            }
        }

        let entry = set.entries[buf]
        let frameBytes = set.height * set.stride
        guard let rawPtr = UnsafeRawPointer(bitPattern: UInt(entry.addr)),
              entry.size >= UInt64(frameBytes) else {
            ackHandler(gen, UInt32(buf))
            return
        }

        let useCopy = firstOfGen || set.entries.count < 2
        let cgImage: CGImage?
        if useCopy {
            let copied = Data(bytes: rawPtr, count: frameBytes)
            cgImage = makeCopiedCGImage(data: copied, width: set.width, height: set.height, stride: set.stride)
        } else {
            cgImage = makeZeroCopyCGImage(ptr: rawPtr, byteCount: frameBytes, width: set.width, height: set.height, stride: set.stride)
        }

        guard let img = cgImage else {
            ackHandler(gen, UInt32(buf))
            return
        }

        DispatchQueue.main.sync {
            CATransaction.begin()
            CATransaction.setDisableActions(true)
            targetLayer.contentsScale = scale
            targetLayer.contents = img
            CATransaction.commit()
            CATransaction.flush()
        }

        lock.lock()
        framesPresented += 1
        if currentSet?.gen == gen {
            genDisplayedOnce = true
        }
        if useCopy {
            held = nil
        } else {
            held = (gen, buf)
        }
        lock.unlock()

        // Release previous held buffer now that layer.contents no longer references it.
        if let prev = prevHeld {
            ackHandler(prev.gen, UInt32(prev.buf))
        }
        if useCopy {
            ackHandler(gen, UInt32(buf))
        }
    }

    /// Snapshots any zero-copy displayed frame onto owned memory (or clears if
    /// `clear` is true) and ACKs the held buffer before entering background.
    func detachForBackground(clear: Bool) {
        lock.lock()
        let prevHeld = held
        let set = currentSet
        let targetLayer = layer
        let scale = layerScale
        held = nil
        lock.unlock()

        var snapshot: CGImage?
        if !clear, let h = prevHeld, let set = set, set.gen == h.gen, h.buf >= 0, h.buf < set.entries.count {
            let entry = set.entries[h.buf]
            let frameBytes = set.height * set.stride
            if let ptr = UnsafeRawPointer(bitPattern: UInt(entry.addr)), entry.size >= UInt64(frameBytes) {
                snapshot = makeCopiedCGImage(data: Data(bytes: ptr, count: frameBytes), width: set.width, height: set.height, stride: set.stride)
            }
        }

        if let targetLayer = targetLayer {
            let apply = {
                CATransaction.begin()
                CATransaction.setDisableActions(true)
                targetLayer.contentsScale = scale
                if clear {
                    targetLayer.contents = nil
                } else if let snap = snapshot {
                    targetLayer.contents = snap
                }
                CATransaction.commit()
                CATransaction.flush()
            }
            if Thread.isMainThread {
                apply()
            } else {
                DispatchQueue.main.sync(execute: apply)
            }
        }

        if let h = prevHeld {
            ackHandler(h.gen, UInt32(h.buf))
        }
    }

    func reset() {
        detachForBackground(clear: true)
        lock.lock()
        currentSet = nil
        genDisplayedOnce = false
        lock.unlock()
    }

    private func makeZeroCopyCGImage(ptr: UnsafeRawPointer, byteCount: Int, width: Int, height: Int, stride: Int) -> CGImage? {
        guard let provider = CGDataProvider(
            dataInfo: nil,
            data: ptr,
            size: byteCount,
            releaseData: { _, _, _ in }
        ) else {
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
