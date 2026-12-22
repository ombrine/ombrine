package css

// SerializeShorthand serializes the shorthand property name from the
// values of its longhands (keyed by longhand name), the way
// ComputedStyle.GetPropertyValue does for shorthands. It lets callers
// (getComputedStyle) substitute resolved longhand values first. It
// returns "" when name is not a shorthand or the values cannot be
// represented by it.
func SerializeShorthand(name string, longhands map[string]string) string {
	d := lookupProp(name)
	if d == nil || !d.isShorthand() {
		return ""
	}
	return serializeComputedShorthand(d.name, longhands, nil)
}
