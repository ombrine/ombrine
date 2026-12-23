package shell

// Platform rules kept free of build tags so they are tested everywhere.

import "strings"

// maxZoneURL bounds each URL written to a Zone.Identifier stream.
const maxZoneURL = 2048

// zoneIdentifier returns the contents of a Windows Zone.Identifier
// stream (Mark of the Web) for a file downloaded from the internet.
func zoneIdentifier(sourceURL, referrerURL string) string {
	s := "[ZoneTransfer]\r\nZoneId=3\r\n"
	if r := sanitizeURL(referrerURL, maxZoneURL); r != "" {
		s += "ReferrerUrl=" + r + "\r\n"
	}
	if h := sanitizeURL(sourceURL, maxZoneURL); h != "" {
		s += "HostUrl=" + h + "\r\n"
	}
	return s
}

// windowsDangerousExts are refused by OpenFile on Windows on top of
// %PATHEXT%: executables, scripts, installers, shortcuts and other
// types whose "open" verb runs code.
var windowsDangerousExts = extSet(`
	.exe .com .bat .cmd .scr .pif .msi .msp .ps1 .vbs .vbe .js .jse .wsf
	.wsh .hta .cpl .msc .lnk .url .reg .jar .appref-ms .application .scf
	.inf .sys .dll .gadget .settingcontent-ms
	.ws .wsc .sct .shb .shs .chm .hlp .mst .msu .mde .ade .adp .xll .xbap
	.ps1xml .ps2 .ps2xml .psc1 .psc2 .psd1 .psm1 .msh .msh1 .msh2 .mshxml
	.msh1xml .msh2xml .library-ms .search-ms .searchconnector-ms .website
	.diagcab .appx .appxbundle .msix .msixbundle .appinstaller .ocx .drv
	.py .pyw .pyz .pyzw .pl .rb .vb .vbscript .ins .isp .its .theme
	.themepack .deskthemepack .rdp .vsto .diagcfg .diagpkg .appcontent-ms
	.wsb .wll .ahk .au3 .dqy .oqy .rqy .odc .pyd .mof .slk .iqy`)

// darwinDangerousExts are refused by OpenFile on macOS: bundles and
// files that LaunchServices hands to a launcher that runs code
// (Terminal command files, Automator workflows, Finder locations that
// may point at executables).
var darwinDangerousExts = extSet(`
	.app .command .tool .terminal .workflow .action .definition .fileloc
	.inetloc .prefpane .qlgenerator .saver .kext .osax .scptd .sh .zsh
	.bash .csh .ksh .jar`)

func extSet(list string) map[string]bool {
	m := map[string]bool{}
	for _, e := range strings.Fields(list) {
		m[e] = true
	}
	return m
}

// checkOpenableWindows refuses executable and script types for the
// Windows path p: every extension in pathext (%PATHEXT%) and
// windowsDangerousExts, case-insensitively; names with trailing dots or
// spaces (which Windows strips, so "a.exe." is "a.exe"); and alternate
// data stream syntax ("a.txt:x.exe").
func checkOpenableWindows(p, pathext string) error {
	rest := p
	if len(rest) >= 2 && rest[1] == ':' {
		rest = rest[2:] // drive letter
	}
	if strings.Contains(rest, ":") {
		return errRefusedADS
	}
	name := rest[strings.LastIndexAny(rest, `\/`)+1:]
	if name == "" || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return errRefusedTrailing
	}
	ext := lowerExt(name)
	if ext == "" {
		return nil
	}
	if windowsDangerousExts[ext] {
		return refusedType(ext)
	}
	for _, e := range strings.Split(pathext, ";") {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		if e == ext {
			return refusedType(ext)
		}
	}
	return nil
}

// checkOpenableDarwin refuses application bundles and launcher types for
// the macOS path p (case-insensitive; a trailing slash is ignored).
func checkOpenableDarwin(p string) error {
	p = strings.TrimRight(p, "/")
	name := p[strings.LastIndexByte(p, '/')+1:]
	if ext := lowerExt(name); darwinDangerousExts[ext] {
		return refusedType(ext)
	}
	return nil
}

// lowerExt returns the lower-cased extension of a file name ("" if none).
func lowerExt(name string) string {
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return "" // a leading dot (".exe") still counts, as on Windows
	}
	return strings.ToLower(name[i:])
}
