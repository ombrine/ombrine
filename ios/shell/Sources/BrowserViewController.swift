import UIKit
import UniformTypeIdentifiers
import Darwin

/// Hosts BrowserView inside the safe area (and above the software keyboard),
/// reports CONFIG updates on layout, rotation, theme, and dynamic-type changes,
/// and presents iOS system UI (document picker, share sheet, privacy curtain).
final class BrowserViewController: UIViewController, UIDocumentPickerDelegate {
    private let shell: Shell
    let browserView: BrowserView

    private var topConstraint: NSLayoutConstraint!
    private var bottomConstraint: NSLayoutConstraint!
    private var leftConstraint: NSLayoutConstraint!
    private var rightConstraint: NSLayoutConstraint!

    private var imeHeightPoints: CGFloat = 0
    private var browserFullscreen = false
    private var privacyCurtain: UIVisualEffectView?
    private var fatalOverlay: UIView?

    private var pendingPickerReq: UInt32?
    private var lastSentConfigKey = ""

    init(shell: Shell) {
        self.shell = shell
        self.browserView = BrowserView(shell: shell)
        super.init(nibName: nil, bundle: nil)
    }

    required init?(coder: NSCoder) {
        fatalError("init(coder:) not used")
    }

    override func viewDidLoad() {
        super.viewDidLoad()
        applyThemeColors()

        browserView.translatesAutoresizingMaskIntoConstraints = false
        view.addSubview(browserView)

        topConstraint = browserView.topAnchor.constraint(equalTo: view.topAnchor)
        bottomConstraint = browserView.bottomAnchor.constraint(equalTo: view.bottomAnchor)
        leftConstraint = browserView.leadingAnchor.constraint(equalTo: view.leadingAnchor)
        rightConstraint = browserView.trailingAnchor.constraint(equalTo: view.trailingAnchor)
        NSLayoutConstraint.activate([topConstraint, bottomConstraint, leftConstraint, rightConstraint])

        NotificationCenter.default.addObserver(
            self,
            selector: #selector(keyboardWillChangeFrame(_:)),
            name: UIResponder.keyboardWillChangeFrameNotification,
            object: nil
        )
        NotificationCenter.default.addObserver(
            self,
            selector: #selector(keyboardWillHide(_:)),
            name: UIResponder.keyboardWillHideNotification,
            object: nil
        )
        #if targetEnvironment(simulator)
        registerSimulatorTestHooks()
        #endif
    }

    override func viewSafeAreaInsetsDidChange() {
        super.viewSafeAreaInsetsDidChange()
        updateLayoutConstraints()
    }

    override func viewDidLayoutSubviews() {
        super.viewDidLayoutSubviews()
        updateLayoutConstraints()
        sendCurrentConfig()
    }

    override func traitCollectionDidChange(_ previousTraitCollection: UITraitCollection?) {
        super.traitCollectionDidChange(previousTraitCollection)
        applyThemeColors()
        sendCurrentConfig(force: true)
    }

    override var prefersStatusBarHidden: Bool { browserFullscreen }
    override var prefersHomeIndicatorAutoHidden: Bool { browserFullscreen }

    // MARK: - Layout & CONFIG

    private func applyThemeColors() {
        let dark = traitCollection.userInterfaceStyle == .dark
        view.backgroundColor = dark
            ? UIColor(red: 0x20 / 255.0, green: 0x21 / 255.0, blue: 0x24 / 255.0, alpha: 1.0)
            : .white
    }

    private func effectiveInsets() -> UIEdgeInsets {
        let safe = view.safeAreaInsets
        if browserFullscreen {
            return UIEdgeInsets(top: 0, left: safe.left, bottom: imeHeightPoints, right: safe.right)
        }
        return UIEdgeInsets(
            top: safe.top,
            left: safe.left,
            bottom: max(safe.bottom, imeHeightPoints),
            right: safe.right
        )
    }

    private func updateLayoutConstraints() {
        let ins = effectiveInsets()
        var changed = false
        if topConstraint.constant != ins.top { topConstraint.constant = ins.top; changed = true }
        if leftConstraint.constant != ins.left { leftConstraint.constant = ins.left; changed = true }
        if rightConstraint.constant != -ins.right { rightConstraint.constant = -ins.right; changed = true }
        if bottomConstraint.constant != -ins.bottom { bottomConstraint.constant = -ins.bottom; changed = true }
        if changed {
            view.layoutIfNeeded()
        }
    }

    func sendCurrentConfig(force: Bool = false) {
        let screen = view.window?.screen ?? UIScreen.main
        let scale = max(1.0, screen.scale)
        let bounds = browserView.bounds
        let surfW = Int(round(bounds.width * scale))
        let surfH = Int(round(bounds.height * scale))
        guard surfW > 0, surfH > 0 else { return }

        shell.presenter.attach(layer: browserView.layer, widthPx: surfW, heightPx: surfH, scale: scale)

        let screenBounds = screen.bounds
        let screenW = Int(round(screenBounds.width * scale))
        let screenH = Int(round(screenBounds.height * scale))
        let ins = effectiveInsets()
        let inL = Int(round(ins.left * scale))
        let inT = Int(round(ins.top * scale))
        let inR = Int(round(ins.right * scale))
        let inB = Int(round(ins.bottom * scale))
        let imePx = Int(round(imeHeightPoints * scale))

        let dpi1000 = Int(round(scale * 160.0 * 1000.0))
        let scaledBody = UIFontMetrics.default.scaledValue(for: 17.0, compatibleWith: traitCollection)
        let fontScale = max(0.5, min(4.0, scaledBody / 17.0))
        let fontScale1000 = Int(round(fontScale * 1000.0))
        let dark: UInt32 = (traitCollection.userInterfaceStyle == .dark) ? 1 : 0
        let orientation: Int = (view.bounds.width > view.bounds.height) ? 2 : 1

        let key = "\(surfW)x\(surfH)|\(dpi1000)|\(fontScale1000)|\(dark)|\(screenW)x\(screenH)|\(inL),\(inT),\(inR),\(inB)|\(imePx)|\(orientation)"
        if !force && key == lastSentConfigKey { return }
        lastSentConfigKey = key

        let enc = WireEnc(capacity: 52)
        enc.i32(surfW)
            .i32(surfH)
            .i32(dpi1000)
            .i32(fontScale1000)
            .u32(dark)
            .i32(screenW)
            .i32(screenH)
            .i32(inL).i32(inT).i32(inR).i32(inB)
            .i32(imePx)
            .i32(orientation)
        shell.sendConfig(enc.done())
    }

    // MARK: - Keyboard Frame Tracking

    @objc private func keyboardWillChangeFrame(_ note: Notification) {
        guard let endFrame = note.userInfo?[UIResponder.keyboardFrameEndUserInfoKey] as? CGRect else { return }
        let localEnd = view.convert(endFrame, from: nil)
        let overlap = max(0, view.bounds.maxY - localEnd.minY)
        imeHeightPoints = overlap
        updateLayoutConstraints()
        sendCurrentConfig()
    }

    @objc private func keyboardWillHide(_ note: Notification) {
        guard imeHeightPoints != 0 else { return }
        imeHeightPoints = 0
        updateLayoutConstraints()
        sendCurrentConfig()
    }

    // MARK: - Title, Fullscreen, Privacy Curtain, Fatal Error

    func setBrowserTitle(_ title: String) {
        view.window?.windowScene?.title = title.isEmpty ? "Ombrine" : title
    }

    func setBrowserFullscreen(_ on: Bool) {
        guard browserFullscreen != on else { return }
        browserFullscreen = on
        setNeedsStatusBarAppearanceUpdate()
        setNeedsUpdateOfHomeIndicatorAutoHidden()
        updateLayoutConstraints()
        sendCurrentConfig(force: true)
    }

    func setSecure(_ on: Bool) {
        if !on {
            setPrivacyCurtainVisible(false)
        }
    }

    func setPrivacyCurtainVisible(_ visible: Bool) {
        if visible {
            guard privacyCurtain == nil else { return }
            let blur = UIVisualEffectView(effect: UIBlurEffect(style: .systemMaterial))
            blur.frame = view.bounds
            blur.autoresizingMask = [.flexibleWidth, .flexibleHeight]
            view.addSubview(blur)
            privacyCurtain = blur
        } else {
            privacyCurtain?.removeFromSuperview()
            privacyCurtain = nil
        }
    }

    func showFatalError(_ message: String) {
        fatalOverlay?.removeFromSuperview()
        let container = UIView(frame: view.bounds)
        container.autoresizingMask = [.flexibleWidth, .flexibleHeight]
        container.backgroundColor = view.backgroundColor

        let label = UILabel()
        label.translatesAutoresizingMaskIntoConstraints = false
        label.numberOfLines = 0
        label.font = UIFont.monospacedSystemFont(ofSize: 14, weight: .regular)
        label.textColor = .label
        label.text = "Ombrine could not start.\n\n\(message)"
        container.addSubview(label)
        NSLayoutConstraint.activate([
            label.leadingAnchor.constraint(equalTo: container.safeAreaLayoutGuide.leadingAnchor, constant: 20),
            label.trailingAnchor.constraint(equalTo: container.safeAreaLayoutGuide.trailingAnchor, constant: -20),
            label.topAnchor.constraint(equalTo: container.safeAreaLayoutGuide.topAnchor, constant: 32),
        ])
        view.addSubview(container)
        fatalOverlay = container
    }

    // MARK: - Share Sheet & File Picker

    func presentShareSheet(title: String, text: String) {
        var items: [Any] = []
        if !text.isEmpty { items.append(text) }
        else if !title.isEmpty { items.append(title) }
        guard !items.isEmpty else { return }
        let avc = UIActivityViewController(activityItems: items, applicationActivities: nil)
        if let pop = avc.popoverPresentationController {
            pop.sourceView = view
            pop.sourceRect = CGRect(x: view.bounds.midX, y: view.bounds.midY, width: 1, height: 1)
            pop.permittedArrowDirections = []
        }
        present(avc, animated: true)
    }

    func presentFilePicker(req: UInt32, multiple: Bool, mimeTypes: [String]) {
        if let old = pendingPickerReq {
            shell.replyError(req: old, status: Wire.replyCancelled)
            pendingPickerReq = nil
        }
        var types: [UTType] = []
        for mime in mimeTypes {
            if mime == "*/*" {
                types = [.item]
                break
            }
            if let ut = UTType(mimeType: mime) {
                types.append(ut)
            }
        }
        if types.isEmpty { types = [.item] }

        pendingPickerReq = req
        let picker = UIDocumentPickerViewController(forOpeningContentTypes: types, asCopy: false)
        picker.allowsMultipleSelection = multiple
        picker.delegate = self
        present(picker, animated: true)
    }

    func documentPickerWasCancelled(_ controller: UIDocumentPickerViewController) {
        guard let req = pendingPickerReq else { return }
        pendingPickerReq = nil
        shell.replyError(req: req, status: Wire.replyCancelled)
    }

    func documentPicker(_ controller: UIDocumentPickerViewController, didPickDocumentsAt urls: [URL]) {
        guard let req = pendingPickerReq else { return }
        pendingPickerReq = nil
        var names: [String] = []
        var fds: [Int32] = []
        defer {
            for fd in fds { Wire.closeQuietly(fd) }
        }
        for url in urls.prefix(Wire.maxFDs) {
            let scoped = url.startAccessingSecurityScopedResource()
            let fd = Darwin.open(url.path, O_RDONLY)
            if scoped { url.stopAccessingSecurityScopedResource() }
            if fd >= 0 {
                fds.append(fd)
                names.append(url.lastPathComponent.isEmpty ? "file" : url.lastPathComponent)
            }
        }
        if fds.isEmpty {
            shell.replyError(req: req, status: Wire.replyCancelled)
            return
        }
        shell.reply(req: req, status: Wire.replyOK, items: names, fds: fds)
    }

    #if targetEnvironment(simulator)
    private var simOrientationLock: UIInterfaceOrientationMask?

    override var supportedInterfaceOrientations: UIInterfaceOrientationMask {
        return simOrientationLock ?? .allButUpsideDown
    }

    private func registerSimulatorTestHooks() {
        let center = CFNotificationCenterGetDarwinNotifyCenter()
        let observer = Unmanaged.passUnretained(self).toOpaque()
        let cb: CFNotificationCallback = { _, obs, name, _, _ in
            guard let obs = obs, let name = name else { return }
            let vc = Unmanaged<BrowserViewController>.fromOpaque(obs).takeUnretainedValue()
            let key = name.rawValue as String
            DispatchQueue.main.async {
                vc.handleSimulatorTestNotification(key)
            }
        }
        for n in ["org.ombrine.test.rotate.landscape", "org.ombrine.test.rotate.portrait", "org.ombrine.test.memwarn"] {
            CFNotificationCenterAddObserver(center, observer, cb, n as CFString, nil, .deliverImmediately)
        }
    }

    private func handleSimulatorTestNotification(_ name: String) {
        if name == "org.ombrine.test.memwarn" {
            shell.handleMemoryWarning()
            return
        }
        guard #available(iOS 16.0, *), let scene = view.window?.windowScene else { return }
        if name == "org.ombrine.test.rotate.landscape" {
            simOrientationLock = .landscapeRight
            setNeedsUpdateOfSupportedInterfaceOrientations()
            scene.requestGeometryUpdate(.iOS(interfaceOrientations: .landscapeRight)) { _ in }
        } else if name == "org.ombrine.test.rotate.portrait" {
            simOrientationLock = .portrait
            setNeedsUpdateOfSupportedInterfaceOrientations()
            scene.requestGeometryUpdate(.iOS(interfaceOrientations: .portrait)) { _ in }
        }
    }
    #endif
}
