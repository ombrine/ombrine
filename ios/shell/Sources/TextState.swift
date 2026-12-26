import Foundation

/// Focused editable state reported by the browser (TEXT_INPUT = 105).
/// Offsets are UTF-16 code units from the start of the editable's value.
struct TextState: Equatable {
    // ptypes.TextInputKind
    static let kindNone = 0
    static let kindText = 1
    static let kindURL = 2
    static let kindEmail = 3
    static let kindNumber = 4
    static let kindDecimal = 5
    static let kindTel = 6
    static let kindPassword = 7
    static let kindSearch = 8

    // ptypes.TextInputAction (browser -> shell)
    static let actionDefault = 0
    static let actionGo = 1
    static let actionSearch = 2
    static let actionSend = 3
    static let actionNext = 4
    static let actionPrevious = 5
    static let actionDone = 6

    // Android EditorInfo.IME_ACTION_* values expected by platform/android/ime.go
    static let imeActionGo: UInt32 = 2
    static let imeActionSearch: UInt32 = 3
    static let imeActionSend: UInt32 = 4
    static let imeActionNext: UInt32 = 5
    static let imeActionDone: UInt32 = 6
    static let imeActionPrevious: UInt32 = 7

    // TEXT_INPUT flags
    static let flagShow: UInt32 = 1
    static let flagMultiline: UInt32 = 2
    static let flagNoLearning: UInt32 = 4
    static let flagHasText: UInt32 = 8
    static let flagSigned: UInt32 = 16

    var kind: Int = 0
    var action: Int = 0
    var flags: UInt32 = 0
    var x0: Int = 0
    var y0: Int = 0
    var x1: Int = 0
    var y1: Int = 0
    var selStart: Int = 0
    var selEnd: Int = 0
    var compStart: Int = -1
    var compEnd: Int = -1
    var textStart: Int = 0
    var text: String = ""

    var hasText: Bool { (flags & Self.flagHasText) != 0 }
    var shouldShow: Bool { (flags & Self.flagShow) != 0 }
    /// The field takes a minus sign, which the decimal pad does not have.
    var isSigned: Bool { (flags & Self.flagSigned) != 0 }
    /// The address bar: the search layout with a Go key. Typed addresses
    /// must not be corrected.
    var isAddress: Bool { kind == Self.kindSearch && action == Self.actionGo }
    var isMultiline: Bool { (flags & Self.flagMultiline) != 0 }
    var noLearning: Bool { (flags & Self.flagNoLearning) != 0 || kind == Self.kindPassword }

    static func decode(from d: inout WireDec) throws -> TextState {
        var s = TextState()
        s.kind = Int(try d.u32())
        s.action = Int(try d.u32())
        s.flags = try d.u32()
        s.x0 = try d.i32()
        s.y0 = try d.i32()
        s.x1 = try d.i32()
        s.y1 = try d.i32()
        s.selStart = try d.i32()
        s.selEnd = try d.i32()
        s.compStart = try d.i32()
        s.compEnd = try d.i32()
        s.textStart = try d.i32()
        s.text = try d.str(max: 64 << 10)
        if s.kind < kindNone || s.kind > kindSearch { s.kind = kindText }
        if s.textStart < 0 { s.textStart = 0 }
        if s.selStart < 0 || s.selEnd < s.selStart {
            let v = max(0, s.selEnd)
            s.selStart = v
            s.selEnd = v
        }
        return s
    }

    /// Whether the keyboard traits (kind, action, multiline, learning) match `other`.
    func sameTraits(as other: TextState?) -> Bool {
        guard let o = other else { return false }
        let mask = ~(Self.flagShow | Self.flagHasText)
        return o.kind == kind && o.action == action && (o.flags & mask) == (flags & mask)
    }

    /// Maps ptypes.TextInputAction to Android EditorInfo.IME_ACTION_* for S_ACTION.
    var wireEditorAction: UInt32 {
        switch action {
        case Self.actionGo: return Self.imeActionGo
        case Self.actionSearch: return Self.imeActionSearch
        case Self.actionSend: return Self.imeActionSend
        case Self.actionNext: return Self.imeActionNext
        case Self.actionPrevious: return Self.imeActionPrevious
        case Self.actionDone: return Self.imeActionDone
        default:
            if kind == Self.kindURL { return Self.imeActionGo }
            if kind == Self.kindSearch { return Self.imeActionSearch }
            return Self.imeActionDone
        }
    }

    var shouldDismissOnAction: Bool {
        switch wireEditorAction {
        case Self.imeActionGo, Self.imeActionSearch, Self.imeActionSend, Self.imeActionDone:
            return true
        default:
            return false
        }
    }
}

/// The focused field's part in a sign-in form (LOGIN_HINT = 119), for
/// iOS AutoFill. It applies to the TEXT_INPUT that follows it.
struct LoginHint: Equatable {
    // ptypes.LoginField
    static let fieldNone: UInt32 = 0
    static let fieldUsername: UInt32 = 1
    static let fieldPassword: UInt32 = 2

    var field: UInt32 = 0
    /// The form's other field can be filled too (LOGIN_FILL = 23).
    var pair = false
    var seq: UInt32 = 0
    var origin = ""

    static func decode(from d: inout WireDec) throws -> LoginHint {
        var h = LoginHint()
        h.field = try d.u32()
        h.pair = try d.u32() != 0
        h.seq = try d.u32()
        h.origin = try d.str(max: 1024)
        if h.field > fieldPassword { return LoginHint() }
        return h
    }

    /// LOGIN_TEXT: text typed for this field.
    func textPayload(_ text: String) -> Data {
        let enc = WireEnc(capacity: 8 + text.utf8.count)
        enc.u32(seq).str(text)
        return enc.done()
    }

    /// The other field of the form, or fieldNone.
    var companion: UInt32 {
        guard pair else { return Self.fieldNone }
        switch field {
        case Self.fieldUsername: return Self.fieldPassword
        case Self.fieldPassword: return Self.fieldUsername
        default: return Self.fieldNone
        }
    }

    func fillPayload(_ value: String) -> Data {
        let enc = WireEnc(capacity: 16 + value.utf8.count)
        enc.u32(seq).u32(companion).str(value)
        return enc.done()
    }
}

/// Decides whether text from UIKit may go to the page. iOS keeps the input
/// view while its password picker is open, and types the picked login into
/// it even if the page closed the keyboard or moved on meanwhile.
struct KeyboardGuard {
    /// The browser asked for the keyboard and has not closed it since.
    private var open = false
    /// The sign-in field (LoginHint.seq) that was focused when something
    /// covered the app or its keyboard: a picker may be open for it.
    private var coveredSeq: UInt32?
    /// That field lost the focus while covered: nothing is accepted, and
    /// the keyboard stays closed, until the user touches the page.
    private var blocked = false

    /// The sign-in field changed, but its TEXT_INPUT, which may close the
    /// keyboard, is still to come: text now would go to the wrong page.
    private var changing = false
    private var seq: UInt32 = 0

    /// The keyboard is open for the page.
    var accepts: Bool { open && !blocked }

    /// Text may go to the page now.
    var takesText: Bool { accepts && !changing }

    /// The browser asks for the keyboard; false when it must stay closed.
    mutating func show() -> Bool {
        if !blocked { open = true }
        return accepts
    }

    mutating func close() { open = false }

    mutating func covered(seq: UInt32) {
        if accepts && coveredSeq == nil && seq != 0 { coveredSeq = seq }
    }

    /// The focused field changed (LOGIN_HINT).
    mutating func focused(seq: UInt32) {
        if self.seq != 0 && seq != self.seq { changing = true }
        self.seq = seq
        if let c = coveredSeq, c != seq {
            blocked = true
            open = false
        }
    }

    /// The TEXT_INPUT after a LOGIN_HINT arrived.
    mutating func described() { changing = false }

    /// The user touched the page or used the keyboard: no picker is open.
    mutating func userActed() {
        coveredSeq = nil
        blocked = false
    }
}

/// Local UTF-16 mirror of the focused editable for synchronous UITextInput
/// queries (autocorrect, IME marked text, emoji surrogate pairs, selection).
/// Pure Foundation so it can be unit-tested outside UIKit.
final class EditableMirror {
    private(set) var state: TextState?
    private var storage = NSMutableString()
    private(set) var textStart: Int = 0
    /// Selection in local UTF-16 offsets within `storage`.
    private(set) var selStart: Int = 0
    private(set) var selEnd: Int = 0
    /// Marked (composing) range in local UTF-16 offsets; -1 when not composing.
    private(set) var markedStart: Int = -1
    private(set) var markedEnd: Int = -1

    var utf16Length: Int { storage.length }
    var string: String { storage as String }
    var hasMarkedText: Bool { markedStart >= 0 && markedEnd >= markedStart }

    var globalSelStart: Int { textStart + selStart }
    var globalSelEnd: Int { textStart + selEnd }

    func applyBrowserState(_ s: TextState) {
        if s.kind == TextState.kindNone {
            state = nil
            storage = NSMutableString()
            textStart = 0
            selStart = 0
            selEnd = 0
            markedStart = -1
            markedEnd = -1
            return
        }
        state = s
        if s.hasText {
            storage = NSMutableString(string: s.text)
            textStart = s.textStart
            selStart = clamp(s.selStart - textStart)
            selEnd = max(selStart, clamp(s.selEnd - textStart))
            if s.compStart >= 0 && s.compEnd >= s.compStart {
                markedStart = clamp(s.compStart - textStart)
                markedEnd = max(markedStart, clamp(s.compEnd - textStart))
            } else {
                markedStart = -1
                markedEnd = -1
            }
        }
    }

    func substring(start: Int, end: Int) -> String {
        let a = clamp(min(start, end))
        let b = clamp(max(start, end))
        guard b > a else { return "" }
        return storage.substring(with: NSRange(location: a, length: b - a))
    }

    func setSelection(start: Int, end: Int) {
        let a = clamp(min(start, end))
        let b = clamp(max(start, end))
        selStart = a
        selEnd = b
    }

    /// Commits text at the marked range (if any) or current selection.
    func insertCommitted(_ text: String) {
        let replaceRange: NSRange
        if hasMarkedText {
            let ms = clamp(markedStart)
            let me = clamp(markedEnd)
            replaceRange = NSRange(location: ms, length: max(0, me - ms))
            markedStart = -1
            markedEnd = -1
        } else {
            let s = clamp(selStart)
            let e = clamp(selEnd)
            replaceRange = NSRange(location: s, length: max(0, e - s))
        }
        storage.replaceCharacters(in: replaceRange, with: text)
        let caret = replaceRange.location + (text as NSString).length
        selStart = caret
        selEnd = caret
    }

    /// Updates marked (composing) text, mirroring UIKit's setMarkedText(_:selectedRange:).
    func setMarked(_ text: String, selectedRange: NSRange) {
        let replaceRange: NSRange
        if hasMarkedText {
            let ms = clamp(markedStart)
            let me = clamp(markedEnd)
            replaceRange = NSRange(location: ms, length: max(0, me - ms))
        } else {
            let s = clamp(selStart)
            let e = clamp(selEnd)
            replaceRange = NSRange(location: s, length: max(0, e - s))
        }
        storage.replaceCharacters(in: replaceRange, with: text)
        let len = (text as NSString).length
        if len == 0 {
            markedStart = -1
            markedEnd = -1
            selStart = replaceRange.location
            selEnd = replaceRange.location
        } else {
            markedStart = replaceRange.location
            markedEnd = replaceRange.location + len
            let relLoc = max(0, min(len, selectedRange.location))
            let relEnd = max(relLoc, min(len, selectedRange.location + selectedRange.length))
            selStart = markedStart + relLoc
            selEnd = markedStart + relEnd
        }
    }

    func unmark() {
        markedStart = -1
        markedEnd = -1
    }

    /// Replaces an arbitrary local UTF-16 range (used by iOS autocorrect).
    /// Returns the global UTF-16 range that was replaced.
    func replaceLocal(start: Int, end: Int, with text: String) -> (globalStart: Int, globalEnd: Int) {
        let a = clamp(min(start, end))
        let b = clamp(max(start, end))
        let ga = textStart + a
        let gb = textStart + b
        storage.replaceCharacters(in: NSRange(location: a, length: b - a), with: text)
        let caret = a + (text as NSString).length
        selStart = caret
        selEnd = caret
        markedStart = -1
        markedEnd = -1
        return (ga, gb)
    }

    /// Computes and applies a single backward deletion on the local mirror.
    /// Returns the number of UTF-16 units deleted before the caret, or 0 if a
    /// non-empty selection was deleted (caller should send Backspace key).
    enum BackwardDeleteAction: Equatable {
        case deleteSelection
        case deleteBefore(utf16Count: Int)
        case composeUpdate(text: String)
        case fallbackBackspace
    }

    func applyDeleteBackward() -> BackwardDeleteAction {
        if hasMarkedText {
            let ms = clamp(markedStart)
            let me = clamp(markedEnd)
            if me > ms {
                let comp = storage.substring(with: NSRange(location: ms, length: me - ms)) as NSString
                let lastRange = comp.rangeOfComposedCharacterSequence(at: comp.length - 1)
                let updated = comp.substring(to: lastRange.location)
                setMarked(updated, selectedRange: NSRange(location: (updated as NSString).length, length: 0))
                return .composeUpdate(text: updated)
            }
        }
        if selEnd > selStart {
            let s = clamp(selStart)
            let e = clamp(selEnd)
            storage.replaceCharacters(in: NSRange(location: s, length: e - s), with: "")
            selEnd = s
            return .deleteSelection
        }
        guard let st = state, st.hasText else {
            return .fallbackBackspace
        }
        let caret = clamp(selStart)
        guard caret > 0 else {
            return textStart > 0 ? .deleteBefore(utf16Count: 1) : .fallbackBackspace
        }
        let charRange = storage.rangeOfComposedCharacterSequence(at: caret - 1)
        let delLen = max(1, caret - charRange.location)
        storage.replaceCharacters(in: NSRange(location: caret - delLen, length: delLen), with: "")
        selStart = caret - delLen
        selEnd = selStart
        return .deleteBefore(utf16Count: delLen)
    }

    private func clamp(_ i: Int) -> Int {
        return max(0, min(storage.length, i))
    }
}
