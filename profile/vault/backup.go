package vault

import (
	"bytes"
	"unicode/utf8"
)

// Data is the vault's content for profile backups (package
// profile/backup): saved logins, the sites never to save a password for,
// addresses and passkeys, in the vault's own JSON format.
type Data struct {
	Logins    []Login   `json:"logins"`
	Never     []string  `json:"never"`
	Addresses []Address `json:"addresses"`
	Passkeys  []Passkey `json:"passkeys,omitempty"`
}

// BackupResult reports what Import did: logins as ImportResult counts
// them, and the passkeys added, replaced by a newer one of the same
// account, or kept because the saved one is newer.
type BackupResult struct {
	ImportResult
	PasskeysAdded, PasskeysUpdated, PasskeysKept int
}

// Export returns the vault's content. The vault must be open (unlocked).
func (v *Vault) Export() (Data, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.state != StateOpen {
		err := v.err
		if err == nil {
			err = ErrLocked
		}
		return Data{}, err
	}
	d := v.d.clone()
	return Data{Logins: d.Logins, Never: d.Never, Addresses: d.Addresses, Passkeys: d.Passkeys}, nil
}

// SanitizeData validates and bounds untrusted data as a vault file is
// (invalid entries dropped, limits applied, bad IDs renewed) and reports
// how many logins, addresses and passkeys were dropped.
func SanitizeData(d Data) (Data, int) {
	n := len(d.Logins) + len(d.Addresses) + len(d.Passkeys)
	p := payload{Logins: d.Logins, Never: d.Never, Addresses: d.Addresses, Passkeys: d.Passkeys}
	var keep []Login
	for _, l := range p.Logins {
		if utf8.ValidString(l.Username) && utf8.ValidString(l.Password) {
			keep = append(keep, l)
		}
	}
	p.Logins = keep
	p.sanitize()
	return Data{Logins: p.Logins, Never: p.Never, Addresses: p.Addresses, Passkeys: p.Passkeys}, n - len(p.Logins) - len(p.Addresses) - len(p.Passkeys)
}

// Import adds d (untrusted; see SanitizeData) to the vault. With replace
// the vault's logins, never-save sites, addresses and passkeys become d's.
// Otherwise a login of a new site and username is added; for one already
// saved the newer password (by the time it was changed) wins and the
// other is kept (Updated or Conflicts); never-save sites and new
// addresses are added. A passkey of an account (site and user handle)
// already saved replaces it when it was created later. Limits drop the
// rest (Skipped).
func (v *Vault) Import(d Data, replace bool) (BackupResult, error) {
	d, dropped := SanitizeData(d)
	var res BackupResult
	res.Skipped = dropped
	now := v.now()
	err := v.mutate(func(p *payload) error {
		if replace {
			for i := range d.Logins {
				if d.Logins[i].Created.IsZero() {
					d.Logins[i].Created = now
				}
			}
			res.Added, res.PasskeysAdded = len(d.Logins), len(d.Passkeys)
			zeroPayload(p)
			p.Logins, p.Never, p.Addresses, p.Passkeys = d.Logins, d.Never, d.Addresses, clonePasskeys(d.Passkeys)
			return nil
		}
		idx := make(map[[2]string]int, len(p.Logins))
		ids := make(map[string]bool, len(p.Logins)+len(p.Addresses))
		for i, l := range p.Logins {
			idx[[2]string{l.Origin, l.Username}] = i
			ids[l.ID] = true
		}
		for _, l := range d.Logins {
			k := [2]string{l.Origin, l.Username}
			if i, ok := idx[k]; ok {
				ex := &p.Logins[i]
				switch {
				case ex.Password == l.Password:
					res.Unchanged++
				case l.Changed.After(ex.Changed):
					ex.Password, ex.Changed, ex.Generated = l.Password, l.Changed, l.Generated
					if l.Note != "" {
						ex.Note = l.Note
					}
					res.Updated++
				default:
					res.Conflicts++
				}
				continue
			}
			if len(p.Logins) >= MaxLogins {
				res.Skipped++
				continue
			}
			if ids[l.ID] {
				l.ID = newID()
			}
			if l.Created.IsZero() {
				l.Created = now
			}
			ids[l.ID] = true
			idx[k] = len(p.Logins)
			p.Logins = append(p.Logins, l)
			res.Added++
		}
		never := make(map[string]bool, len(p.Never))
		for _, o := range p.Never {
			never[o] = true
		}
		for _, o := range d.Never {
			if !never[o] && len(p.Never) < MaxNever {
				never[o] = true
				p.Never = append(p.Never, o)
			}
		}
		for _, a := range p.Addresses {
			ids[a.ID] = true
		}
	next:
		for _, a := range d.Addresses {
			for _, x := range p.Addresses {
				if sameAddress(x, a) {
					continue next
				}
			}
			if len(p.Addresses) >= MaxAddresses {
				res.Skipped++
				continue
			}
			if ids[a.ID] {
				a.ID = newID()
			}
			ids[a.ID] = true
			p.Addresses = append(p.Addresses, a)
		}
		importPasskeys(p, d.Passkeys, &res)
		return nil
	})
	return res, err
}

// importPasskeys merges sanitized passkeys into p (see Import).
func importPasskeys(p *payload, ks []Passkey, res *BackupResult) {
	acct := make(map[string]int, len(p.Passkeys))
	ids := make(map[string]bool, len(p.Passkeys))
	for i, k := range p.Passkeys {
		acct[k.Container+"\x00"+k.RPID+"\x00"+string(k.UserHandle)] = i
		ids[k.ID] = true
	}
	for _, k := range ks {
		key := k.Container + "\x00" + k.RPID + "\x00" + string(k.UserHandle)
		if i, ok := acct[key]; ok {
			ex := &p.Passkeys[i]
			switch {
			case bytes.Equal(ex.CredentialID, k.CredentialID):
				res.Unchanged++
			case k.Created.After(ex.Created):
				zero(ex.PrivateKey)
				k.ID = ex.ID
				k.PrivateKey = bytes.Clone(k.PrivateKey)
				*ex = k
				res.PasskeysUpdated++
			default:
				res.PasskeysKept++
			}
			continue
		}
		if len(p.Passkeys) >= MaxPasskeys {
			res.Skipped++
			continue
		}
		if ids[k.ID] {
			k.ID = newID()
		}
		ids[k.ID] = true
		acct[key] = len(p.Passkeys)
		k.PrivateKey = bytes.Clone(k.PrivateKey)
		p.Passkeys = append(p.Passkeys, k)
		res.PasskeysAdded++
	}
	// one credential ID per site: sanitize drops a duplicate that came in
	// under another account
	p.sanitizePasskeys()
}
