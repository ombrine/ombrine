package whatwgurl

import "strconv"

// URL API getters and setters (URL Standard section 6.1). The
// HTMLHyperlinkElementUtils and Location bindings share them.

// Protocol is the protocol getter.
func (u *URL) Protocol() string { return u.Scheme + ":" }

// Setters never let the href grow past MaxInput (the parser's own input
// limit, so the result always parses again): an input over the limit is
// ignored and a change that makes the URL too long is undone.

// bounded runs the setter body f for input v under that rule.
func (u *URL) bounded(v string, f func()) {
	if len(v) > MaxInput {
		return
	}
	old := *u
	old.Path = append([]string(nil), u.Path...)
	f()
	if u.serializedLen() > MaxInput {
		*u = old
	}
}

// serializedLen is len(u.Serialize(false)) without building it.
func (u *URL) serializedLen() int {
	n := len(u.Scheme) + 1
	if u.HasHost {
		n += 2 + len(u.Username) + 1 + len(u.Password) + 1 + len(u.Host) + 6
	}
	if u.Opaque {
		n += len(u.OpaquePath)
	} else {
		n += 2
		for _, s := range u.Path {
			n += 1 + len(s)
		}
	}
	return n + 1 + len(u.Query) + 1 + len(u.Fragment)
}

// SetProtocol is the protocol setter.
func (u *URL) SetProtocol(v string) {
	u.bounded(v, func() { BasicParse(v+":", u, StateSchemeStart) })
}

// SetUsername is the username setter.
func (u *URL) SetUsername(v string) {
	if u.CannotHaveCredentials() {
		return
	}
	u.bounded(v, func() { u.Username = PercentEncode(v, &UserinfoSet) })
}

// SetPassword is the password setter.
func (u *URL) SetPassword(v string) {
	if u.CannotHaveCredentials() {
		return
	}
	u.bounded(v, func() { u.Password = PercentEncode(v, &UserinfoSet) })
}

// SetHost is the host setter.
func (u *URL) SetHost(v string) {
	if u.Opaque {
		return
	}
	u.bounded(v, func() { BasicParse(v, u, StateHost) })
}

// Hostname is the hostname getter.
func (u *URL) Hostname() string {
	if !u.HasHost {
		return ""
	}
	return u.Host
}

// SetHostname is the hostname setter.
func (u *URL) SetHostname(v string) {
	if u.Opaque {
		return
	}
	u.bounded(v, func() { BasicParse(v, u, StateHostname) })
}

// PortString is the port getter.
func (u *URL) PortString() string {
	if u.Port < 0 {
		return ""
	}
	return strconv.Itoa(u.Port)
}

// SetPort is the port setter.
func (u *URL) SetPort(v string) {
	if u.CannotHaveCredentials() {
		return
	}
	if v == "" {
		u.Port = -1
		return
	}
	u.bounded(v, func() { BasicParse(v, u, StatePort) })
}

// SetPathname is the pathname setter.
func (u *URL) SetPathname(v string) {
	if u.Opaque {
		return
	}
	u.bounded(v, func() {
		u.Path = nil
		BasicParse(v, u, StatePathStart)
	})
}

// Search is the search getter.
func (u *URL) Search() string {
	if !u.HasQuery || u.Query == "" {
		return ""
	}
	return "?" + u.Query
}

// SetSearch is the search setter (qe: document encoding, nil for UTF-8).
// It returns the resulting query, which a URLSearchParams object
// associated with the URL reflects ("" when the query became null).
func (u *URL) SetSearch(v string, qe QueryEncoder) string {
	if v == "" {
		u.Query, u.HasQuery = "", false
		return ""
	}
	if v[0] == '?' {
		v = v[1:]
	}
	u.bounded(v, func() {
		u.Query, u.HasQuery = "", true
		BasicParseEncoded(v, u, StateQuery, qe)
	})
	return u.Query
}

// Hash is the hash getter.
func (u *URL) Hash() string {
	if !u.HasFragment || u.Fragment == "" {
		return ""
	}
	return "#" + u.Fragment
}

// SetHash is the hash setter.
func (u *URL) SetHash(v string) {
	if v == "" {
		u.Fragment, u.HasFragment = "", false
		return
	}
	if v[0] == '#' {
		v = v[1:]
	}
	u.bounded(v, func() {
		u.Fragment, u.HasFragment = "", true
		BasicParse(v, u, StateFragment)
	})
}
