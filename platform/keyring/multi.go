package keyring

// MultiUnprotector is implemented by protectors whose keyring can hold
// several secrets for one vault (the Secret Service: another program may
// create an item with the same attributes, or an older keyring may be
// restored). UnprotectAll returns every distinct candidate key, in the
// keyring's order; the caller keeps the one that opens the vault, so a
// stray item is not mistaken for a damaged vault file.
type MultiUnprotector interface {
	UnprotectAll(id string, blob []byte) ([][]byte, error)
}
