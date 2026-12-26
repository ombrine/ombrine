import UIKit

/// Position within EditableMirror's local UTF-16 buffer.
final class BrowserTextPosition: UITextPosition {
    let offset: Int
    init(_ offset: Int) { self.offset = offset }
}

/// Range within EditableMirror's local UTF-16 buffer.
final class BrowserTextRange: UITextRange {
    let startOffset: Int
    let endOffset: Int

    init(start: Int, end: Int) {
        self.startOffset = min(start, end)
        self.endOffset = max(start, end)
    }

    override var start: UITextPosition { BrowserTextPosition(startOffset) }
    override var end: UITextPosition { BrowserTextPosition(endOffset) }
    override var isEmpty: Bool { startOffset == endOffset }
}

/// Stands for the other field of the page's sign-in form. iOS AutoFill puts
/// a login's user name and password into two text inputs side by side in the
/// view hierarchy, but the page is a single view; this field, covered by the
/// page, takes the half that is not for the focused field.
private final class LoginCompanionField: UITextField {
    var onFill: ((String) -> Void)?

    init(field: UInt32) {
        super.init(frame: CGRect(x: 0, y: 0, width: 1, height: 1))
        let password = field == LoginHint.fieldPassword
        textContentType = password ? .password : .username
        isSecureTextEntry = password
        isAccessibilityElement = false
        addAction(UIAction { [weak self] _ in
            guard let self = self, let value = self.text, !value.isEmpty else { return }
            self.text = nil
            // UIKit fills the inputs in view order. Queue this half, so that
            // it always follows the text of the focused field.
            DispatchQueue.main.async { self.onFill?(value) }
        }, for: .editingChanged)
    }

    required init?(coder: NSCoder) {
        fatalError("init(coder:) not used")
    }
}

/// Main rendering surface for the Go browser. Displays frames via CALayer,
/// forwards multi-touch events, left-edge swipe back, hardware keyboard presses,
/// and implements UITextInput/UIKeyInput/UITextInputTraits for soft keyboard,
/// autocorrect, IME composition, and emoji.
final class BrowserView: UIView, UITextInput, UITextInputTraits {
    private let shell: Shell
    private let mirror = EditableMirror()
    private var activeTouches: [ObjectIdentifier: Int32] = [:]
    private var edgeBackGesture: UIScreenEdgePanGestureRecognizer?
    private var login = LoginHint()
    private var loginChanged = false
    private var companion: LoginCompanionField?
    private var keyboard = KeyboardGuard()

    // UITextInput properties
    weak var inputDelegate: UITextInputDelegate?
    var markedTextStyle: [NSAttributedString.Key: Any]?
    lazy var tokenizer: UITextInputTokenizer = UITextInputStringTokenizer(textInput: self)

    init(shell: Shell) {
        self.shell = shell
        super.init(frame: .zero)
        isMultipleTouchEnabled = true
        isOpaque = false
        backgroundColor = .clear
        layer.contentsGravity = .resize

        let edge = UIScreenEdgePanGestureRecognizer(target: self, action: #selector(handleEdgeBack(_:)))
        edge.edges = .left
        edge.delaysTouchesBegan = false
        edge.cancelsTouchesInView = true
        addGestureRecognizer(edge)
        edgeBackGesture = edge
        NotificationCenter.default.addObserver(
            self, selector: #selector(keyboardCovered),
            name: UIResponder.keyboardWillHideNotification, object: nil)
    }

    required init?(coder: NSCoder) {
        fatalError("init(coder:) not used")
    }

    /// AutoFill makes the view first responder again before it types a
    /// picked login: not after the browser closed the keyboard.
    override var canBecomeFirstResponder: Bool { keyboard.accepts }

    /// A system picker may be opening over the focused sign-in field.
    @objc func keyboardCovered() {
        keyboard.covered(seq: login.seq)
    }

    private func closeKeyboard() {
        keyboard.close()
        updateCompanion()
        if isFirstResponder {
            resignFirstResponder()
        }
    }

    private var pixelScale: CGFloat {
        window?.screen.scale ?? UIScreen.main.scale
    }

    // MARK: - Edge Swipe Back

    @objc private func handleEdgeBack(_ gr: UIScreenEdgePanGestureRecognizer) {
        if gr.state == .ended {
            let tx = gr.translation(in: self).x
            let vx = gr.velocity(in: self).x
            if tx > 48 || vx > 350 {
                shell.sendBack()
            }
        }
    }

    // MARK: - Multi-Touch -> S_TOUCH

    override func touchesBegan(_ touches: Set<UITouch>, with event: UIEvent?) {
        keyboard.userActed()
        let sorted = Array(touches)
        for touch in sorted {
            let key = ObjectIdentifier(touch)
            let isFirst = activeTouches.isEmpty
            let pid = allocatePointerID()
            activeTouches[key] = pid
            sendTouch(
                action: isFirst ? Wire.actionDown : Wire.actionPointerDown,
                changedTouch: touch,
                allTouches: event?.allTouches ?? touches,
                timestamp: touch.timestamp
            )
        }
    }

    override func touchesMoved(_ touches: Set<UITouch>, with event: UIEvent?) {
        guard let any = touches.first else { return }
        sendTouch(
            action: Wire.actionMove,
            changedTouch: any,
            allTouches: event?.allTouches ?? touches,
            timestamp: any.timestamp
        )
    }

    override func touchesEnded(_ touches: Set<UITouch>, with event: UIEvent?) {
        let sorted = Array(touches)
        for touch in sorted {
            let key = ObjectIdentifier(touch)
            guard activeTouches[key] != nil else { continue }
            let isLast = (activeTouches.count <= 1)
            sendTouch(
                action: isLast ? Wire.actionUp : Wire.actionPointerUp,
                changedTouch: touch,
                allTouches: event?.allTouches ?? touches,
                timestamp: touch.timestamp
            )
            activeTouches.removeValue(forKey: key)
        }
    }

    override func touchesCancelled(_ touches: Set<UITouch>, with event: UIEvent?) {
        if let any = touches.first, !activeTouches.isEmpty {
            sendTouch(
                action: Wire.actionCancel,
                changedTouch: any,
                allTouches: event?.allTouches ?? touches,
                timestamp: any.timestamp
            )
        }
        for touch in touches {
            activeTouches.removeValue(forKey: ObjectIdentifier(touch))
        }
    }

    private func allocatePointerID() -> Int32 {
        let used = Set(activeTouches.values)
        for id in Int32(0)..<Int32(255) {
            if !used.contains(id) { return id }
        }
        return 0
    }

    private func sendTouch(action: UInt32, changedTouch: UITouch, allTouches: Set<UITouch>, timestamp: TimeInterval) {
        // Collect all currently tracked touches (plus changedTouch for up/pointerUp).
        var ordered: [(id: Int32, touch: UITouch)] = []
        ordered.reserveCapacity(min(activeTouches.count, 10))
        let changedKey = ObjectIdentifier(changedTouch)
        for t in allTouches {
            let k = ObjectIdentifier(t)
            if let pid = activeTouches[k] {
                ordered.append((pid, t))
            }
        }
        if !ordered.contains(where: { ObjectIdentifier($0.touch) == changedKey }),
           let pid = activeTouches[changedKey] {
            ordered.append((pid, changedTouch))
        }
        ordered.sort { $0.id < $1.id }
        if ordered.count > 10 {
            ordered = Array(ordered.prefix(10))
        }
        guard !ordered.isEmpty else { return }

        let actionIndex = ordered.firstIndex(where: { ObjectIdentifier($0.touch) == changedKey }) ?? 0
        let scale = Float(pixelScale)
        let timeMs = UInt32(truncatingIfNeeded: Int64(timestamp * 1000.0))
        let seq = shell.nextSeq()

        let enc = WireEnc(capacity: 24 + ordered.count * 24)
        enc.u32(action)
            .u32(UInt32(actionIndex))
            .u32(timeMs)
            .u32(seq)
            .u32(0) // meta
            .u32(UInt32(ordered.count))

        for entry in ordered {
            let loc = entry.touch.location(in: self)
            let pressure: Float
            if entry.touch.maximumPossibleForce > 0 {
                pressure = Float(entry.touch.force / entry.touch.maximumPossibleForce)
            } else {
                pressure = (action == Wire.actionUp || action == Wire.actionPointerUp) ? 0 : 1
            }
            let major = Float(entry.touch.majorRadius * 2) * scale
            let tool: UInt32
            switch entry.touch.type {
            case .pencil: tool = Wire.toolStylus
            case .indirectPointer: tool = Wire.toolMouse
            default: tool = Wire.toolFinger
            }
            enc.i32(Int(entry.id))
                .f32(Float(loc.x) * scale)
                .f32(Float(loc.y) * scale)
                .f32(pressure)
                .f32(major)
                .u32(tool)
        }
        shell.send(type: Wire.sTouch, payload: enc.done())
    }

    // MARK: - Hardware Keyboard -> S_KEY

    override func pressesBegan(_ presses: Set<UIPress>, with event: UIPressesEvent?) {
        var handled = false
        for press in presses {
            if let key = press.key, sendHardwareKey(key, down: true) {
                handled = true
            }
        }
        if !handled {
            super.pressesBegan(presses, with: event)
        }
    }

    override func pressesEnded(_ presses: Set<UIPress>, with event: UIPressesEvent?) {
        var handled = false
        for press in presses {
            if let key = press.key, sendHardwareKey(key, down: false) {
                handled = true
            }
        }
        if !handled {
            super.pressesEnded(presses, with: event)
        }
    }

    private func sendHardwareKey(_ key: UIKey, down: Bool) -> Bool {
        let kc = KeyMap.androidKeyCode(fromHID: key.keyCode.rawValue)
        let meta = KeyMap.androidMeta(from: key.modifierFlags)
        let uni = KeyMap.unicodeScalar(for: key)

        // When a text field has focus and no Ctrl/Cmd/Alt modifier is pressed,
        // let UIKit's UITextInput handle IME composition (including Backspace,
        // Return, and navigation keys) and normal character typing.
        let hasShortcutMod = key.modifierFlags.contains(.command)
            || key.modifierFlags.contains(.control)
            || key.modifierFlags.contains(.alternate)
        if isFirstResponder && !hasShortcutMod {
            if mirror.hasMarkedText {
                return false
            }
            if mirror.state != nil && uni >= 0x20 && kc != KeyMap.keycodeBackspace && kc != KeyMap.keycodeEnter {
                return false
            }
        }
        guard kc != 0 || uni != 0 else { return false }

        let seq = shell.nextSeq()
        let enc = WireEnc(capacity: 28)
        enc.u32(down ? 1 : 0)
            .u32(kc)
            .u32(UInt32(key.keyCode.rawValue))
            .u32(uni)
            .u32(meta)
            .u32(0) // repeat
            .u32(seq)
        shell.send(type: Wire.sKey, payload: enc.done())
        return true
    }

    private func sendKeyPress(keycode: UInt32) {
        let seqDown = shell.nextSeq()
        let down = WireEnc(capacity: 28)
        down.u32(1).u32(keycode).u32(0).u32(0).u32(0).u32(0).u32(seqDown)
        shell.send(type: Wire.sKey, payload: down.done())

        let seqUp = shell.nextSeq()
        let up = WireEnc(capacity: 28)
        up.u32(0).u32(keycode).u32(0).u32(0).u32(0).u32(0).u32(seqUp)
        shell.send(type: Wire.sKey, payload: up.done())
    }

    // MARK: - Browser TEXT_INPUT Synchronization

    /// Precedes the TEXT_INPUT of the same field (applyTextState reloads the
    /// keyboard for both); no text is taken in between.
    func applyLoginHint(_ h: LoginHint) {
        guard h != login else { return }
        login = h
        loginChanged = true
        companion?.removeFromSuperview()
        companion = nil
        keyboard.focused(seq: h.seq)
        if keyboard.accepts {
            updateCompanion() // applyTextState does it if a TEXT_INPUT must come first
        } else {
            closeKeyboard()
        }
    }

    /// The field for the other half of a login exists only while the
    /// keyboard is open for a sign-in field.
    private func updateCompanion() {
        guard keyboard.takesText, login.companion != LoginHint.fieldNone, let parent = superview else {
            companion?.removeFromSuperview()
            companion = nil
            return
        }
        guard companion == nil else { return }
        let h = login
        let c = LoginCompanionField(field: h.companion)
        c.onFill = { [weak self] value in
            guard let self = self, self.keyboard.takesText else { return }
            self.shell.send(type: Wire.sLoginFill, payload: h.fillPayload(value))
        }
        parent.insertSubview(c, belowSubview: self)
        companion = c
    }

    func applyTextState(_ s: TextState) {
        keyboard.described()
        let old = mirror.state
        if s.kind == TextState.kindNone {
            inputDelegate?.selectionWillChange(self)
            inputDelegate?.textWillChange(self)
            mirror.applyBrowserState(s)
            inputDelegate?.textDidChange(self)
            inputDelegate?.selectionDidChange(self)
            closeKeyboard()
            return
        }

        let traitsChanged = !s.sameTraits(as: old) || loginChanged
        loginChanged = false
        inputDelegate?.selectionWillChange(self)
        inputDelegate?.textWillChange(self)
        mirror.applyBrowserState(s)
        inputDelegate?.textDidChange(self)
        inputDelegate?.selectionDidChange(self)

        if s.shouldShow && keyboard.show() {
            updateCompanion()
            if !isFirstResponder {
                becomeFirstResponder()
            } else if traitsChanged {
                reloadInputViews()
            }
        } else {
            updateCompanion()
            if isFirstResponder && traitsChanged {
                reloadInputViews()
            }
        }
    }

    // MARK: - UITextInputTraits

    // UITextInputTraits declares these as optional { get set } properties, and
    // UIKit looks them up by Objective-C selector. A get-only property only
    // "nearly matches": Swift then keeps it from Objective-C, and iOS silently
    // uses the defaults (plain keyboard, no Go key, passwords not secure). The
    // setters do nothing: the browser decides the traits (TEXT_INPUT).

    /// Does not compile when a trait stops being visible to UIKit.
    private static let traitSelectors: [Selector] = [
        #selector(getter: BrowserView.keyboardType),
        #selector(getter: BrowserView.returnKeyType),
        #selector(getter: BrowserView.isSecureTextEntry),
        #selector(getter: BrowserView.autocorrectionType),
        #selector(getter: BrowserView.spellCheckingType),
        #selector(getter: BrowserView.autocapitalizationType),
        #selector(getter: BrowserView.smartQuotesType),
        #selector(getter: BrowserView.smartDashesType),
        #selector(getter: BrowserView.textContentType),
    ]

    var keyboardType: UIKeyboardType {
        get {
            switch mirror.state?.kind ?? TextState.kindText {
            case TextState.kindURL: return .URL
            case TextState.kindEmail: return .emailAddress
            case TextState.kindNumber: return .numberPad
            case TextState.kindDecimal:
                return mirror.state?.isSigned == true ? .numbersAndPunctuation : .decimalPad
            case TextState.kindTel: return .phonePad
            case TextState.kindSearch: return .webSearch
            default: return .default
            }
        }
        set {}
    }

    var returnKeyType: UIReturnKeyType {
        get {
            guard let st = mirror.state else { return .default }
            switch st.action {
            case TextState.actionGo: return .go
            case TextState.actionSearch: return .search
            case TextState.actionSend: return .send
            case TextState.actionNext: return .next
            case TextState.actionDone: return .done
            default:
                if st.isMultiline { return .default }
                if st.kind == TextState.kindURL { return .go }
                if st.kind == TextState.kindSearch { return .search }
                return .done
            }
        }
        set {}
    }

    var isSecureTextEntry: Bool {
        get {
            return mirror.state?.kind == TextState.kindPassword
        }
        set {}
    }

    var autocorrectionType: UITextAutocorrectionType {
        get {
            guard let st = mirror.state else { return .no }
            if st.noLearning || login.field != LoginHint.fieldNone { return .no }
            switch st.kind {
            case TextState.kindText, TextState.kindSearch:
                return st.isAddress ? .no : .yes
            default:
                return .no
            }
        }
        set {}
    }

    var spellCheckingType: UITextSpellCheckingType {
        get {
            return autocorrectionType == .yes ? .yes : .no
        }
        set {}
    }

    var autocapitalizationType: UITextAutocapitalizationType {
        get {
            guard let st = mirror.state else { return .none }
            switch st.kind {
            case TextState.kindText:
                return st.isMultiline ? .sentences : .none
            default:
                return .none
            }
        }
        set {}
    }

    var smartQuotesType: UITextSmartQuotesType {
        get {
            return autocorrectionType == .yes ? .default : .no
        }
        set {}
    }

    var smartDashesType: UITextSmartDashesType {
        get {
            return autocorrectionType == .yes ? .default : .no
        }
        set {}
    }

    /// Makes iOS show its Passwords button above the keyboard. A password
    /// field without a login hint (one in a frame) must not have the button:
    /// iOS would list every login and name no site. For a secure field it
    /// shows the button even with no type, an unrelated type or no site; the
    /// type for one-time codes is the one that turns it off.
    var textContentType: UITextContentType! {
        get {
            if login.field == LoginHint.fieldUsername { return .username }
            if login.field == LoginHint.fieldPassword { return .password }
            return isSecureTextEntry ? .oneTimeCode : nil
        }
        set {}
    }

    /// Tells AutoFill which site the login is for, so that password managers
    /// list its logins first. There is no public API for apps that draw web
    /// pages themselves; this is the method WebKit's WKContentView answers
    /// (WKContentViewInteraction.mm, _autofillContext). An iOS that does not
    /// ask for it shows the app's name and all logins instead.
    @objc(_autofillContext)
    func autofillContext() -> [AnyHashable: Any]? {
        guard login.field != LoginHint.fieldNone, let url = NSURL(string: login.origin) else { return nil }
        return ["_WebViewURL": url]
    }

    // MARK: - UIKeyInput

    var hasText: Bool {
        return mirror.utf16Length > 0 || (mirror.state?.hasText == false)
    }

    func insertText(_ text: String) {
        guard keyboard.takesText else { return }
        keyboard.userActed()
        if let st = mirror.state, !st.isMultiline && (text == "\n" || text == "\r") {
            let act = st.wireEditorAction
            let enc = WireEnc(capacity: 4)
            enc.u32(act)
            shell.send(type: Wire.sAction, payload: enc.done())
            if st.shouldDismissOnAction {
                closeKeyboard()
            }
            return
        }
        mirror.insertCommitted(text)
        sendCommit(text)
    }

    /// Text for a sign-in field names the field, so that the browser drops
    /// it when the focus has moved on.
    private func sendCommit(_ text: String) {
        if login.seq != 0 {
            shell.send(type: Wire.sLoginText, payload: login.textPayload(text))
            return
        }
        let enc = WireEnc(capacity: 8 + text.utf8.count)
        enc.i32(1).str(text)
        shell.send(type: Wire.sCommit, payload: enc.done())
    }

    func deleteBackward() {
        guard keyboard.takesText else { return }
        switch mirror.applyDeleteBackward() {
        case .composeUpdate(let updated):
            let enc = WireEnc(capacity: 8 + updated.utf8.count)
            enc.i32(1).str(updated)
            shell.send(type: Wire.sCompose, payload: enc.done())
        case .deleteSelection, .fallbackBackspace:
            sendKeyPress(keycode: KeyMap.keycodeBackspace)
        case .deleteBefore(let count):
            let enc = WireEnc(capacity: 8)
            enc.i32(count).i32(0)
            shell.send(type: Wire.sDelete, payload: enc.done())
        }
    }

    // MARK: - UITextInput

    var beginningOfDocument: UITextPosition { BrowserTextPosition(0) }
    var endOfDocument: UITextPosition { BrowserTextPosition(mirror.utf16Length) }

    var selectedTextRange: UITextRange? {
        get {
            BrowserTextRange(start: mirror.selStart, end: mirror.selEnd)
        }
        set {
            guard let r = newValue as? BrowserTextRange else { return }
            mirror.setSelection(start: r.startOffset, end: r.endOffset)
            let enc = WireEnc(capacity: 8)
            enc.i32(mirror.globalSelStart).i32(mirror.globalSelEnd)
            shell.send(type: Wire.sSelect, payload: enc.done())
        }
    }

    var markedTextRange: UITextRange? {
        guard mirror.hasMarkedText else { return nil }
        return BrowserTextRange(start: mirror.markedStart, end: mirror.markedEnd)
    }

    func text(in range: UITextRange) -> String? {
        guard let r = range as? BrowserTextRange else { return nil }
        return mirror.substring(start: r.startOffset, end: r.endOffset)
    }

    func replace(_ range: UITextRange, withText text: String) {
        guard keyboard.takesText, let r = range as? BrowserTextRange else { return }
        if mirror.hasMarkedText {
            shell.send(type: Wire.sFinish)
        }
        let (gStart, gEnd) = mirror.replaceLocal(start: r.startOffset, end: r.endOffset, with: text)
        if text.isEmpty {
            // Collapse caret to end of range and delete backwards so exact range is removed.
            let sel = WireEnc(capacity: 8)
            sel.i32(gEnd).i32(gEnd)
            shell.send(type: Wire.sSelect, payload: sel.done())
            let len = max(0, gEnd - gStart)
            if len > 0 {
                let del = WireEnc(capacity: 8)
                del.i32(len).i32(0)
                shell.send(type: Wire.sDelete, payload: del.done())
            }
        } else {
            let sel = WireEnc(capacity: 8)
            sel.i32(gStart).i32(gEnd)
            shell.send(type: Wire.sSelect, payload: sel.done())
            sendCommit(text)
        }
    }

    func setMarkedText(_ markedText: String?, selectedRange: NSRange) {
        guard keyboard.takesText else { return }
        let text = markedText ?? ""
        mirror.setMarked(text, selectedRange: selectedRange)
        let enc = WireEnc(capacity: 8 + text.utf8.count)
        enc.i32(1).str(text)
        shell.send(type: Wire.sCompose, payload: enc.done())
    }

    func unmarkText() {
        guard mirror.hasMarkedText else { return }
        mirror.unmark()
        shell.send(type: Wire.sFinish)
    }

    func textRange(from fromPosition: UITextPosition, to toPosition: UITextPosition) -> UITextRange? {
        guard let a = fromPosition as? BrowserTextPosition,
              let b = toPosition as? BrowserTextPosition else { return nil }
        return BrowserTextRange(start: a.offset, end: b.offset)
    }

    func position(from position: UITextPosition, offset: Int) -> UITextPosition? {
        guard let p = position as? BrowserTextPosition else { return nil }
        let next = p.offset + offset
        guard next >= 0, next <= mirror.utf16Length else { return nil }
        return BrowserTextPosition(next)
    }

    func position(from position: UITextPosition, in direction: UITextLayoutDirection, offset: Int) -> UITextPosition? {
        switch direction {
        case .left, .up:
            return self.position(from: position, offset: -offset)
        case .right, .down:
            return self.position(from: position, offset: offset)
        @unknown default:
            return nil
        }
    }

    func compare(_ position: UITextPosition, to other: UITextPosition) -> ComparisonResult {
        guard let a = position as? BrowserTextPosition,
              let b = other as? BrowserTextPosition else { return .orderedSame }
        if a.offset < b.offset { return .orderedAscending }
        if a.offset > b.offset { return .orderedDescending }
        return .orderedSame
    }

    func offset(from: UITextPosition, to toPosition: UITextPosition) -> Int {
        guard let a = from as? BrowserTextPosition,
              let b = toPosition as? BrowserTextPosition else { return 0 }
        return b.offset - a.offset
    }

    func position(within range: UITextRange, farthestIn direction: UITextLayoutDirection) -> UITextPosition? {
        guard let r = range as? BrowserTextRange else { return nil }
        switch direction {
        case .left, .up: return BrowserTextPosition(r.startOffset)
        case .right, .down: return BrowserTextPosition(r.endOffset)
        @unknown default: return BrowserTextPosition(r.startOffset)
        }
    }

    func characterRange(byExtending position: UITextPosition, in direction: UITextLayoutDirection) -> UITextRange? {
        guard let p = position as? BrowserTextPosition else { return nil }
        switch direction {
        case .left, .up: return BrowserTextRange(start: 0, end: p.offset)
        case .right, .down: return BrowserTextRange(start: p.offset, end: mirror.utf16Length)
        @unknown default: return BrowserTextRange(start: p.offset, end: p.offset)
        }
    }

    func baseWritingDirection(for position: UITextPosition, in direction: UITextStorageDirection) -> NSWritingDirection {
        return .natural
    }

    func setBaseWritingDirection(_ writingDirection: NSWritingDirection, for range: UITextRange) {}

    func firstRect(for range: UITextRange) -> CGRect {
        return caretRect(for: range.start)
    }

    func caretRect(for position: UITextPosition) -> CGRect {
        guard let st = mirror.state else { return .zero }
        let s = max(1, pixelScale)
        let x = CGFloat(st.x0) / s
        let y = CGFloat(st.y0) / s
        let w = max(2, CGFloat(st.x1 - st.x0) / s)
        let h = max(16, CGFloat(st.y1 - st.y0) / s)
        return CGRect(x: x, y: y, width: w, height: h)
    }

    func selectionRects(for range: UITextRange) -> [UITextSelectionRect] {
        return []
    }

    func closestPosition(to point: CGPoint) -> UITextPosition? {
        return BrowserTextPosition(mirror.selEnd)
    }

    func closestPosition(to point: CGPoint, within range: UITextRange) -> UITextPosition? {
        return range.end
    }

    func characterRange(at point: CGPoint) -> UITextRange? {
        return BrowserTextRange(start: mirror.selStart, end: mirror.selEnd)
    }
}
