package html

// LookupNamedReference returns the replacement text of the HTML named
// character reference "&name;" (name without '&' and ';'). The XML parser
// uses it for documents whose DOCTYPE names an XHTML or MathML public
// identifier (HTML "Parsing XML documents").
func LookupNamedReference(name string) (string, bool) {
	if name == "" || len(name) >= maxEntityNameLen {
		return "", false
	}
	v, ok := entities[name+";"]
	return v, ok
}
