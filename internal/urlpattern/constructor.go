package urlpattern

// Constructor string parsing (URL Pattern Standard section 1.6).

type cState uint8

const (
	csInit cState = iota
	csProtocol
	csAuthority
	csUsername
	csPassword
	csHostname
	csPort
	csPathname
	csSearch
	csHash
	csDone
)

var cStateKey = [...]string{
	csProtocol: "protocol",
	csUsername: "username",
	csPassword: "password",
	csHostname: "hostname",
	csPort:     "port",
	csPathname: "pathname",
	csSearch:   "search",
	csHash:     "hash",
}

type ctorParser struct {
	interrupt      func() bool
	input          []rune
	tokens         []token
	result         Init
	componentStart int
	index          int
	increment      int
	groupDepth     int
	ipv6Depth      int
	special        bool
	state          cState
}

// parseConstructorString implements "parse a constructor string".
func parseConstructorString(input string, interrupt func() bool) (Init, error) {
	in := []rune(input)
	toks, err := tokenize(in, false)
	if err != nil {
		return nil, err
	}
	p := &ctorParser{input: in, tokens: toks, result: Init{}, interrupt: interrupt}
	// Every iteration either advances the index or changes state in a way
	// that can only happen a bounded number of times; the guard is a
	// belt-and-braces bound.
	guard := 8*len(p.tokens) + 64
	for p.index < len(p.tokens) {
		guard--
		if guard < 0 {
			return nil, errorf("constructor string too complex")
		}
		p.increment = 1
		if p.tokens[p.index].typ == tEnd {
			if p.state == csInit {
				p.rewind()
				if p.isHashPrefix() {
					p.changeState(csHash, 1)
				} else if p.isSearchPrefix() {
					p.changeState(csSearch, 1)
				} else {
					p.changeState(csPathname, 0)
				}
				p.index += p.increment
				continue
			}
			if p.state == csAuthority {
				p.rewindAndSet(csHostname)
				p.index += p.increment
				continue
			}
			p.changeState(csDone, 0)
			break
		}
		if p.isGroupOpen() {
			p.groupDepth++
			p.index += p.increment
			continue
		}
		if p.groupDepth > 0 {
			if p.isGroupClose() {
				p.groupDepth--
			} else {
				p.index += p.increment
				continue
			}
		}
		switch p.state {
		case csInit:
			if p.isProtocolSuffix() {
				p.rewindAndSet(csProtocol)
			}
		case csProtocol:
			if p.isProtocolSuffix() {
				if err := p.computeSpecial(); err != nil {
					return nil, err
				}
				next, skip := csPathname, 1
				if p.nextIsAuthoritySlashes() {
					next, skip = csAuthority, 3
				} else if p.special {
					next = csAuthority
				}
				p.changeState(next, skip)
			}
		case csAuthority:
			if p.isIdentityTerminator() {
				p.rewindAndSet(csUsername)
			} else if p.isPathnameStart() || p.isSearchPrefix() || p.isHashPrefix() {
				p.rewindAndSet(csHostname)
			}
		case csUsername:
			if p.isPasswordPrefix() {
				p.changeState(csPassword, 1)
			} else if p.isIdentityTerminator() {
				p.changeState(csHostname, 1)
			}
		case csPassword:
			if p.isIdentityTerminator() {
				p.changeState(csHostname, 1)
			}
		case csHostname:
			if p.isIPv6Open() {
				p.ipv6Depth++
			} else if p.isIPv6Close() {
				p.ipv6Depth--
			} else if p.isPortPrefix() && p.ipv6Depth == 0 {
				p.changeState(csPort, 1)
			} else if p.isPathnameStart() {
				p.changeState(csPathname, 0)
			} else if p.isSearchPrefix() {
				p.changeState(csSearch, 1)
			} else if p.isHashPrefix() {
				p.changeState(csHash, 1)
			}
		case csPort:
			if p.isPathnameStart() {
				p.changeState(csPathname, 0)
			} else if p.isSearchPrefix() {
				p.changeState(csSearch, 1)
			} else if p.isHashPrefix() {
				p.changeState(csHash, 1)
			}
		case csPathname:
			if p.isSearchPrefix() {
				p.changeState(csSearch, 1)
			} else if p.isHashPrefix() {
				p.changeState(csHash, 1)
			}
		case csSearch:
			if p.isHashPrefix() {
				p.changeState(csHash, 1)
			}
		}
		p.index += p.increment
	}
	if p.result.has("hostname") && !p.result.has("port") {
		p.result["port"] = ""
	}
	return p.result, nil
}

func (p *ctorParser) changeState(ns cState, skip int) {
	st := p.state
	if st != csInit && st != csAuthority && st != csDone {
		p.result[cStateKey[st]] = p.makeComponentString()
	}
	if st != csInit && ns != csDone {
		early := st == csProtocol || st == csAuthority || st == csUsername || st == csPassword
		if early && (ns == csPort || ns == csPathname || ns == csSearch || ns == csHash) && !p.result.has("hostname") {
			p.result["hostname"] = ""
		}
		upToPort := early || st == csHostname || st == csPort
		if upToPort && (ns == csSearch || ns == csHash) && !p.result.has("pathname") {
			if p.special {
				p.result["pathname"] = "/"
			} else {
				p.result["pathname"] = ""
			}
		}
		if (upToPort || st == csPathname) && ns == csHash && !p.result.has("search") {
			p.result["search"] = ""
		}
	}
	p.state = ns
	p.index += skip
	p.componentStart = p.index
	p.increment = 0
}

func (p *ctorParser) rewind() {
	p.index = p.componentStart
	p.increment = 0
}

func (p *ctorParser) rewindAndSet(s cState) {
	p.rewind()
	p.state = s
}

func (p *ctorParser) safeToken(i int) *token {
	if i >= 0 && i < len(p.tokens) {
		return &p.tokens[i]
	}
	return &p.tokens[len(p.tokens)-1]
}

func (p *ctorParser) isNonSpecialPatternChar(i int, v string) bool {
	t := p.safeToken(i)
	if t.value != v {
		return false
	}
	return t.typ == tChar || t.typ == tEscapedChar || t.typ == tInvalidChar
}

func (p *ctorParser) isProtocolSuffix() bool { return p.isNonSpecialPatternChar(p.index, ":") }

func (p *ctorParser) nextIsAuthoritySlashes() bool {
	return p.isNonSpecialPatternChar(p.index+1, "/") && p.isNonSpecialPatternChar(p.index+2, "/")
}

func (p *ctorParser) isIdentityTerminator() bool { return p.isNonSpecialPatternChar(p.index, "@") }
func (p *ctorParser) isPasswordPrefix() bool     { return p.isNonSpecialPatternChar(p.index, ":") }
func (p *ctorParser) isPortPrefix() bool         { return p.isNonSpecialPatternChar(p.index, ":") }
func (p *ctorParser) isPathnameStart() bool      { return p.isNonSpecialPatternChar(p.index, "/") }
func (p *ctorParser) isHashPrefix() bool         { return p.isNonSpecialPatternChar(p.index, "#") }
func (p *ctorParser) isIPv6Open() bool           { return p.isNonSpecialPatternChar(p.index, "[") }
func (p *ctorParser) isIPv6Close() bool          { return p.isNonSpecialPatternChar(p.index, "]") }

func (p *ctorParser) isSearchPrefix() bool {
	if p.isNonSpecialPatternChar(p.index, "?") {
		return true
	}
	if p.safeToken(p.index).value != "?" {
		return false
	}
	prev := p.index - 1
	if prev < 0 {
		return true
	}
	switch p.safeToken(prev).typ {
	case tName, tRegexp, tClose, tAsterisk:
		return false
	}
	return true
}

func (p *ctorParser) isGroupOpen() bool  { return p.safeToken(p.index).typ == tOpen }
func (p *ctorParser) isGroupClose() bool { return p.safeToken(p.index).typ == tClose }

func (p *ctorParser) makeComponentString() string {
	t := p.safeToken(p.index)
	start := p.safeToken(p.componentStart).index
	end := t.index
	if start > end || end > len(p.input) {
		return ""
	}
	return string(p.input[start:end])
}

func (p *ctorParser) computeSpecial() error {
	o := defaultOptions
	o.interrupt = p.interrupt
	c, err := compileComponent(p.makeComponentString(), canonProtocol, o)
	if err != nil {
		return err
	}
	if c.matchesSpecialScheme() {
		p.special = true
	}
	return nil
}
