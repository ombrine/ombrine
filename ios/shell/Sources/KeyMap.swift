import Foundation
#if canImport(UIKit)
import UIKit
#endif

/// Maps USB HID keyboard usages (UIKeyboardHIDUsage) and modifier flags to the
/// Android KeyEvent keycodes and meta masks expected by platform/android/keys.go.
enum KeyMap {
    // Android KeyEvent meta bits (platform/android/keys.go)
    static let metaShift: UInt32 = 0x1
    static let metaAlt: UInt32 = 0x2
    static let metaCtrl: UInt32 = 0x1000
    static let metaMeta: UInt32 = 0x10000
    static let metaCapsLock: UInt32 = 0x100000

    // Android keycode for Backspace / Delete
    static let keycodeBackspace: UInt32 = 67
    static let keycodeEnter: UInt32 = 66

    /// Maps a USB HID usage code (UIKeyboardHIDUsage.rawValue) to an Android keycode.
    static func androidKeyCode(fromHID hid: Int) -> UInt32 {
        // Letters A (0x04) .. Z (0x1D) -> Android 29..54
        if hid >= 0x04 && hid <= 0x1D {
            return UInt32(29 + (hid - 0x04))
        }
        // Digits 1..9 (0x1E..0x26) -> Android 8..16; 0 (0x27) -> Android 7
        if hid >= 0x1E && hid <= 0x26 {
            return UInt32(8 + (hid - 0x1E))
        }
        if hid == 0x27 { return 7 }
        // F1..F12 (0x3A..0x45) -> Android 131..142
        if hid >= 0x3A && hid <= 0x45 {
            return UInt32(131 + (hid - 0x3A))
        }
        // Numpad 1..9 (0x59..0x61) -> Android 145..153; Numpad 0 (0x62) -> 144
        if hid >= 0x59 && hid <= 0x61 {
            return UInt32(145 + (hid - 0x59))
        }
        if hid == 0x62 { return 144 }

        switch hid {
        case 0x28: return 66  // Return -> ENTER
        case 0x29: return 111 // Escape -> ESCAPE
        case 0x2A: return 67  // DeleteOrBackspace -> DEL
        case 0x2B: return 61  // Tab -> TAB
        case 0x2C: return 62  // Spacebar -> SPACE
        case 0x2D: return 69  // Hyphen -> MINUS
        case 0x2E: return 70  // EqualSign -> EQUALS
        case 0x2F: return 71  // OpenBracket -> LEFT_BRACKET
        case 0x30: return 72  // CloseBracket -> RIGHT_BRACKET
        case 0x31: return 73  // Backslash -> BACKSLASH
        case 0x33: return 74  // Semicolon -> SEMICOLON
        case 0x34: return 75  // Quote -> APOSTROPHE
        case 0x35: return 68  // GraveAccentAndTilde -> GRAVE
        case 0x36: return 55  // Comma -> COMMA
        case 0x37: return 56  // Period -> PERIOD
        case 0x38: return 76  // Slash -> SLASH
        case 0x39: return 115 // CapsLock -> CAPS_LOCK
        case 0x46: return 120 // PrintScreen -> SYSRQ
        case 0x47: return 116 // ScrollLock -> SCROLL_LOCK
        case 0x48: return 121 // Pause -> BREAK
        case 0x49: return 124 // Insert -> INSERT
        case 0x4A: return 122 // Home -> MOVE_HOME
        case 0x4B: return 92  // PageUp -> PAGE_UP
        case 0x4C: return 112 // DeleteForward -> FORWARD_DEL
        case 0x4D: return 123 // End -> MOVE_END
        case 0x4E: return 93  // PageDown -> PAGE_DOWN
        case 0x4F: return 22  // RightArrow -> DPAD_RIGHT
        case 0x50: return 21  // LeftArrow -> DPAD_LEFT
        case 0x51: return 20  // DownArrow -> DPAD_DOWN
        case 0x52: return 19  // UpArrow -> DPAD_UP
        case 0x53: return 143 // KeypadNumLock -> NUM_LOCK
        case 0x54: return 154 // KeypadSlash -> NUMPAD_DIVIDE
        case 0x55: return 155 // KeypadAsterisk -> NUMPAD_MULTIPLY
        case 0x56: return 156 // KeypadHyphen -> NUMPAD_SUBTRACT
        case 0x57: return 157 // KeypadPlus -> NUMPAD_ADD
        case 0x58: return 160 // KeypadEnter -> NUMPAD_ENTER
        case 0x63: return 158 // KeypadPeriod -> NUMPAD_DOT
        case 0x65: return 174 // Application -> MENU / ContextMenu
        case 0xE0: return 113 // LeftControl -> CTRL_LEFT
        case 0xE1: return 59  // LeftShift -> SHIFT_LEFT
        case 0xE2: return 57  // LeftAlt -> ALT_LEFT
        case 0xE3: return 117 // LeftGUI -> META_LEFT
        case 0xE4: return 114 // RightControl -> CTRL_RIGHT
        case 0xE5: return 60  // RightShift -> SHIFT_RIGHT
        case 0xE6: return 58  // RightAlt -> ALT_RIGHT
        case 0xE7: return 118 // RightGUI -> META_RIGHT
        default: return 0
        }
    }

    #if canImport(UIKit)
    static func androidMeta(from flags: UIKeyModifierFlags) -> UInt32 {
        var meta: UInt32 = 0
        if flags.contains(.shift) { meta |= metaShift }
        if flags.contains(.alternate) { meta |= metaAlt }
        if flags.contains(.control) { meta |= metaCtrl }
        if flags.contains(.command) { meta |= metaMeta }
        if flags.contains(.alphaShift) { meta |= metaCapsLock }
        return meta
    }

    static func unicodeScalar(for key: UIKey) -> UInt32 {
        // Use charactersIgnoringModifiers when Cmd/Ctrl is held so shortcuts
        // carry the base letter, matching Android's GoView.java.
        let mods = key.modifierFlags
        let s: String
        if mods.contains(.control) || mods.contains(.command) {
            s = key.charactersIgnoringModifiers
        } else {
            s = key.characters
        }
        guard let first = s.unicodeScalars.first else { return 0 }
        let v = first.value
        // Ignore UIKit private-use special key constants (0xF700..0xF8FF).
        if v >= 0xF700 && v <= 0xF8FF { return 0 }
        return v
    }
    #endif
}
