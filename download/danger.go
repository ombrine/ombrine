package download

import (
	"io"
	"os"
	"strings"
	"unicode"
)

// Danger is the danger level of a downloaded file type.
type Danger int

const (
	// DangerNone: the file type is not known to be dangerous.
	DangerNone Danger = iota
	// DangerFile: dangerous file type, Chromium's "This type of file can
	// harm your computer". The download needs the user's explicit Keep
	// before it completes.
	DangerFile
)

// String returns a short name for d.
func (d Danger) String() string {
	switch d {
	case DangerNone:
		return "none"
	case DangerFile:
		return "dangerous-file"
	}
	return "danger(?)"
}

// dangerousExts is derived from Chromium's download_file_types.asciipb: the
// extensions whose danger level is DANGEROUS or ALLOW_ON_USER_GESTURE on at
// least one of Windows, macOS, Linux/ChromeOS or Android, so a file that is
// harmless here is still flagged when it is copied to another OS. Grouped by
// where they matter:
//
//   - Windows executables, installers and libraries: exe com scr pif msi msp
//     mst msc msix msixbundle appx appxbundle cpl dll ocx sys drv efi xll
//     gadget application appref-ms xbap vsix
//   - Windows scripts and script hosts: bat cmd ps1 ps1xml ps2 ps2xml psc1
//     psc2 psd1 psm1 vb vbe vbs js jse ws wsc wsf wsh hta sct shb shs mshxml
//     msh msh1 msh2 msh1xml msh2xml
//   - Windows shortcuts, shell and settings files: lnk url website scf inf
//     ins isp reg settingcontent-ms library-ms search-ms searchconnector-ms
//     theme themepack desklink xnk mof cpi iqy slk
//   - Windows help and Office/Access executables: chm hlp ade adp mad maf
//     mag mam maq mar mas mat mau mav maw mda mdb mde mdt mdw mdz accda
//     accdb accde accdr accdu
//   - Mountable disk images that may auto-run (Windows, macOS): vhd vhdx
//     dmg dmgpart smi sparsebundle sparseimage udif cdr toast dvdr imgpart
//     ndif
//   - macOS apps, installers, scripts and bundles: app pkg mpkg command tool
//     terminal osx scpt scptd applescript workflow action definition dylib
//     kext prefpane osax osas plugin bundle mobileconfig fileloc inetloc
//     webloc
//   - Unix scripts and packages (Linux/BSD/ChromeOS): sh bash csh ksh tcsh
//     zsh fish desktop run appimage flatpak flatpakref snap deb rpm py pyc
//     pyo pyw pyz pl pm rb php
//   - Android: apk aab xapk apks
//   - Java and cross-platform runtimes: jar jnlp class swf spl xpi crx oxt
//     air
//   - Remote desktop, connection, installer and shell-integration files
//     (Windows rdp ... au3, macOS afploc ... provisionprofile, Linux kdelnk
//     ... service): they connect, install or register something when
//     opened (fable-sec3 DL-6)
//
// Deliberately not included: "bin" (mostly firmware and data), archives
// (zip, rar, 7z, tar, gz: their contents are checked when extracted), and
// html/svg/xml (ALLOW_ON_USER_GESTURE in Chromium, but flagging every saved
// page would train users to click Keep). iso and img are not flagged (they
// mount without running anything on current Windows and macOS) but
// IsExecutable still refuses to open them.
var dangerousExts = toSet(`
exe com scr pif msi msp mst msc msix msixbundle appx appxbundle cpl dll ocx
sys drv efi xll gadget application appref-ms xbap vsix
bat cmd ps1 ps1xml ps2 ps2xml psc1 psc2 psd1 psm1 vb vbe vbs js jse ws wsc
wsf wsh hta sct shb shs mshxml msh msh1 msh2 msh1xml msh2xml
lnk url website scf inf ins isp reg settingcontent-ms library-ms search-ms
searchconnector-ms theme themepack desklink xnk mof cpi iqy slk
chm hlp ade adp mad maf mag mam maq mar mas mat mau mav maw mda mdb mde mdt
mdw mdz accda accdb accde accdr accdu
vhd vhdx dmg dmgpart smi sparsebundle sparseimage udif cdr toast dvdr imgpart
ndif
app pkg mpkg command tool terminal osx scpt scptd applescript workflow action
definition dylib kext prefpane osax osas plugin bundle mobileconfig fileloc
inetloc webloc
sh bash csh ksh tcsh zsh fish desktop run appimage flatpak flatpakref snap deb
rpm py pyc pyo pyw pyz pl pm rb php
apk aab xapk apks
jar jnlp class swf spl xpi crx oxt air
rdp appcontent-ms deskthemepack vsto diagcab diagcfg diagpkg appinstaller msu
dqy oqy rqy odc pyd pyzw wsb wll ahk au3 vbscript its
afploc ftploc vncloc nfsloc atloc mailloc saver qlgenerator wdgt xip shortcut
mdimporter safariextz mobileprovision provisionprofile
kdelnk flatpakrepo vv remmina ovpn nmconnection service
`)

// openRefusedExts are not dangerous enough for a warning but must still not
// be handed to the OS default handler: it would mount or install them.
// Office macro documents, certificates, cabinets and OneNote files are
// listed here rather than warned about: they are common downloads, but
// the OS handler would run their macros, import the certificate or
// unpack the cabinet.
var openRefusedExts = toSet(`iso img so ko elf out prg crdownload partial
download cab cer crt der p7b pfx p12 spc one docm dotm xlsm xltm xlam xlsb xla
pptm potm ppam ppsm ppa sldm vsdm vstm vssm cdxml`)

func toSet(list string) map[string]bool {
	m := make(map[string]bool)
	for _, e := range strings.Fields(list) {
		m[e] = true
	}
	return m
}

// fileExt returns the lower-case final extension of name without the dot,
// after dropping what Windows ignores at the end of a name (dots, spaces)
// and anything after a ':' (NTFS alternate data streams).
func fileExt(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	if i := strings.IndexByte(name, ':'); i >= 0 {
		name = name[:i]
	}
	name = strings.TrimRightFunc(name, func(r rune) bool { return r == '.' || unicode.IsSpace(r) })
	i := strings.LastIndexByte(name, '.')
	if i < 0 || len(name)-i > 32 {
		return ""
	}
	return strings.ToLower(name[i+1:])
}

// DangerOf classifies a file name by extension like Chromium's
// download_file_types.asciipb across OSes (see dangerousExts). The name
// should be sanitized; a trailing ".download" added for shell-integrated
// extensions is not dangerous.
func DangerOf(name string) Danger {
	if dangerousExts[fileExt(name)] {
		return DangerFile
	}
	return DangerNone
}

// IsExecutable reports file types the browser must never open itself, even
// through the OS default handler: every DangerFile type (executables,
// installers, scripts, shortcuts, .desktop/.command/.app bundles, disk
// images that may auto-run) plus disk images, native libraries and
// incomplete downloads. Ordinary archives such as zip are not included.
func IsExecutable(name string) bool {
	e := fileExt(name)
	return dangerousExts[e] || openRefusedExts[e]
}

// executableMIMEs are declared types of programs, installers and
// launchers. A download declared as one of them is dangerous whatever its
// name says: a name without (or with an unknown) extension is handed to
// the OS, which on Linux picks the handler from the content (a PE file
// goes to Wine, a .deb to the software installer).
var executableMIMEs = toSet(`
application/x-msdownload application/x-msdos-program application/x-ms-dos-executable
application/vnd.microsoft.portable-executable application/x-dosexec application/x-winexe
application/x-msi application/x-ms-installer application/x-ole-storage application/x-ms-shortcut
application/x-ms-application application/x-bat application/x-msdos-batch application/hta
application/x-executable application/x-elf application/x-sharedlib application/x-pie-executable
application/x-mach-binary application/x-apple-diskimage application/x-newton-compatible-pkg
application/vnd.apple.installer+xml
application/vnd.debian.binary-package application/x-debian-package application/x-deb
application/x-rpm application/x-redhat-package-manager application/vnd.flatpak
application/vnd.flatpak.ref application/vnd.flatpak.repo application/vnd.snap application/x-appimage
application/x-desktop application/x-shellscript text/x-shellscript application/x-sh application/x-csh
application/vnd.android.package-archive application/x-java-jnlp-file application/java-archive
application/x-java-archive
`)

// executableMagic reports content that is a program, installer or
// launcher by its first bytes: PE (MZ), ELF, Mach-O (also fat binaries,
// which share 0xCAFEBABE with Java classes: both run), ar-format .deb,
// RPM, and, when the name has no recognised document extension, scripts
// (#!), .desktop entries and Flatpak references.
func executableMagic(name string, head []byte) bool {
	has := func(p string) bool { return len(head) >= len(p) && string(head[:len(p)]) == p }
	switch {
	case has("MZ"), has("\x7fELF"),
		has("\xfe\xed\xfa\xce"), has("\xfe\xed\xfa\xcf"), has("\xce\xfa\xed\xfe"), has("\xcf\xfa\xed\xfe"),
		has("\xca\xfe\xba\xbe"), has("\xca\xfe\xba\xbf"), has("\xbe\xba\xfe\xca"), has("\xbf\xba\xfe\xca"),
		has("!<arch>\ndebian"), has("\xed\xab\xee\xdb"):
		return true
	}
	if e := fileExt(name); e != "" && knownExts["."+e] {
		return false // a text document: its handler shows it
	}
	t := head
	if len(t) >= 3 && string(t[:3]) == "\xef\xbb\xbf" {
		t = t[3:]
	}
	for len(t) > 0 && (t[0] == ' ' || t[0] == '\t' || t[0] == '\r' || t[0] == '\n') {
		t = t[1:]
	}
	if len(t) >= 2 && t[0] == '#' && t[1] == '!' {
		return true
	}
	// Freedesktop .desktop / Flatpak ini files allow leading blank and '#'
	// comment lines before the section header.
	for len(t) > 0 {
		for len(t) > 0 && (t[0] == ' ' || t[0] == '\t' || t[0] == '\r' || t[0] == '\n') {
			t = t[1:]
		}
		if len(t) > 0 && t[0] == '#' {
			nl := 0
			for nl < len(t) && t[nl] != '\n' {
				nl++
			}
			if nl >= len(t) {
				break
			}
			t = t[nl+1:]
			continue
		}
		break
	}
	for _, p := range []string{"[Desktop Entry]", "[Flatpak Ref]", "[Flatpak Repo]", "[KDE Desktop Entry]"} {
		if len(t) >= len(p) && string(t[:len(p)]) == p {
			return true
		}
	}
	return false
}

// knownExts are the extensions of the built-in MIME table (documents,
// media, archives): a file carrying one is opened by that type's handler,
// not by one chosen from its content.
var knownExts = func() map[string]bool {
	m := make(map[string]bool, len(mimeExtensions))
	for _, e := range mimeExtensions {
		m[e] = true
	}
	return m
}()

// DangerOfContent is DangerOf that also considers the declared MIME type
// and the first bytes of the file (fable-sec3 DL-3): a name without a
// dangerous extension is still dangerous when the server declares an
// executable type or the content is a program.
func DangerOfContent(name, mime string, head []byte) Danger {
	if d := DangerOf(name); d != DangerNone {
		return d
	}
	if executableMIMEs[normalizeMIME(mime)] || executableMagic(name, head) {
		return DangerFile
	}
	return DangerNone
}

// sniffLen is how much of a file executableMagic looks at.
const sniffLen = 512

// fileHead reads the first sniffLen bytes of path (nil on error).
func fileHead(path string) []byte {
	f, err := os.OpenFile(path, os.O_RDONLY|oNoFollow, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	b := make([]byte, sniffLen)
	n, _ := io.ReadFull(f, b)
	return b[:n]
}
