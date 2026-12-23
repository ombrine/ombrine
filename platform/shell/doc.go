// Package shell hands downloaded files to the operating system: reveal a
// file in the file manager, open it with the user's default application,
// and tag it as coming from the internet.
//
// The browser never executes anything itself: no process or helper is
// spawned. Every action is a request to a system component that applies
// its own policy:
//
//   - Linux and other unix: the org.freedesktop.FileManager1 service and
//     the xdg-desktop-portal OpenURI interface, reached over the D-Bus
//     session bus by a small pure-Go client (dbus_unix.go). Files are passed
//     to the portal as file descriptors, never as command lines.
//     MarkFromWeb sets the freedesktop user.xdg.origin.url /
//     user.xdg.referrer.url extended attributes (Linux only).
//   - macOS: NSWorkspace (Finder reveal, LaunchServices default handler,
//     which applies Gatekeeper to quarantined files) and the
//     com.apple.quarantine extended attribute.
//   - Windows: SHOpenFolderAndSelectItems and the ShellExecute "open" verb
//     (the registered default handler); MarkFromWeb writes the
//     Zone.Identifier alternate data stream (Mark of the Web, ZoneId=3).
//
// As defence in depth OpenFile refuses executable and script types on
// Windows (every %PATHEXT% extension plus a fixed list of dangerous
// extensions, and names with trailing dots or spaces), and application
// bundles, Terminal command files and other launchers on macOS. Callers
// should still offer "show in folder" for such files.
//
// All functions require an absolute, cleaned path, never panic, finish in
// bounded time (about 5 s) and are safe to call from any goroutine.
package shell
