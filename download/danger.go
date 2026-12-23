package download

import (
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
`)

// openRefusedExts are not dangerous enough for a warning but must still not
// be handed to the OS default handler: it would mount or install them.
var openRefusedExts = toSet(`iso img so ko elf out prg crdownload partial
download`)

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
