package vault

import (
	"strings"
	"time"
	"unicode/utf8"
)

// Address is a saved name/contact/address profile used to fill forms by
// their autocomplete tokens (HTML "autofill detail tokens").
type Address struct {
	ID           string    `json:"id"`
	GivenName    string    `json:"givenName,omitempty"`
	AddlName     string    `json:"additionalName,omitempty"`
	FamilyName   string    `json:"familyName,omitempty"`
	Organization string    `json:"organization,omitempty"`
	Street       string    `json:"street,omitempty"` // street-address; lines separated by "\n"
	City         string    `json:"city,omitempty"`   // address-level2
	Region       string    `json:"region,omitempty"` // address-level1 (state, province)
	PostalCode   string    `json:"postalCode,omitempty"`
	Country      string    `json:"country,omitempty"` // ISO 3166-1 alpha-2 code or a name
	Email        string    `json:"email,omitempty"`
	Phone        string    `json:"phone,omitempty"`
	Created      time.Time `json:"created"`
	LastUsed     time.Time `json:"lastUsed,omitempty"`
	TimesUsed    int       `json:"timesUsed,omitempty"`
}

// AddressFields lists the editable fields (about:addresses, CSV-like
// round trips): key, label.
var AddressFields = []struct{ Key, Label string }{
	{"given-name", "First name"},
	{"additional-name", "Middle name"},
	{"family-name", "Last name"},
	{"organization", "Organization"},
	{"street-address", "Street address"},
	{"address-level2", "City"},
	{"address-level1", "State / province / region"},
	{"postal-code", "Postal code"},
	{"country", "Country"},
	{"email", "Email"},
	{"tel", "Phone"},
}

func (a *Address) ptr(key string) *string {
	switch key {
	case "given-name":
		return &a.GivenName
	case "additional-name":
		return &a.AddlName
	case "family-name":
		return &a.FamilyName
	case "organization":
		return &a.Organization
	case "street-address":
		return &a.Street
	case "address-level2":
		return &a.City
	case "address-level1":
		return &a.Region
	case "postal-code":
		return &a.PostalCode
	case "country":
		return &a.Country
	case "email":
		return &a.Email
	case "tel":
		return &a.Phone
	}
	return nil
}

// Get returns the stored field key (an AddressFields key).
func (a Address) Get(key string) string {
	if p := a.ptr(key); p != nil {
		return *p
	}
	return ""
}

// Set sets the stored field key (an AddressFields key); unknown keys are
// ignored.
func (a *Address) Set(key, value string) {
	if p := a.ptr(key); p != nil {
		*p = value
	}
}

func (a *Address) sanitize() {
	for _, f := range AddressFields {
		p := a.ptr(f.Key)
		s := strings.ToValidUTF8(*p, "")
		s = strings.Map(func(r rune) rune {
			if r == '\n' && f.Key == "street-address" {
				return r
			}
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, s)
		*p = truncate(strings.TrimSpace(s), MaxFieldLen)
	}
}

// IsEmpty reports whether no field is set.
func (a Address) IsEmpty() bool {
	for _, f := range AddressFields {
		if a.Get(f.Key) != "" {
			return false
		}
	}
	return true
}

// FullName joins the name parts.
func (a Address) FullName() string {
	var parts []string
	for _, s := range []string{a.GivenName, a.AddlName, a.FamilyName} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, " ")
}

// Label is a one-line summary for suggestion lists.
func (a Address) Label() string {
	main := a.FullName()
	if main == "" {
		main = a.Organization
	}
	if main == "" {
		main = a.Email
	}
	sub := firstLine(a.Street)
	if sub == "" {
		sub = a.City
	}
	if sub == "" {
		sub = a.Email
	}
	if sub == main {
		sub = ""
	}
	if main != "" && sub != "" {
		return main + ", " + sub
	}
	return main + sub
}

func firstLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(l)
}

// streetLine returns line n (1-based) of the street; the last requested
// line gets the remaining lines joined (address-line3 or a form with
// fewer line fields).
func streetLine(s string, n, of int) string {
	lines := strings.Split(s, "\n")
	if n > len(lines) {
		return ""
	}
	if n == of {
		return strings.TrimSpace(strings.Join(lines[n-1:], ", "))
	}
	return strings.TrimSpace(lines[n-1])
}

// Value returns what to fill into a field whose autocomplete field name
// is token (e.g. "given-name", "address-line1", "tel-national"). lines is
// the number of address-line fields of the form (for address-lineN). ""
// means the address has nothing for that field.
func (a Address) Value(token string, lines int) string {
	switch token {
	case "name":
		return a.FullName()
	case "given-name", "additional-name", "family-name", "organization", "street-address",
		"address-level1", "address-level2", "postal-code", "email", "tel":
		return a.Get(token)
	case "country":
		return a.Country
	case "country-name":
		if n := CountryName(a.Country); n != "" {
			return n
		}
		return a.Country
	case "address-line1", "address-line2", "address-line3":
		if lines < 1 {
			lines = 1
		}
		n := int(token[len(token)-1] - '0')
		if n > lines {
			return ""
		}
		return streetLine(a.Street, n, lines)
	case "tel-national":
		p := strings.TrimSpace(a.Phone)
		if strings.HasPrefix(p, "+") {
			// drop a country code we know nothing about: keep digits after
			// the first separator
			if i := strings.IndexAny(p, " -."); i > 0 {
				return strings.TrimSpace(p[i+1:])
			}
		}
		return p
	case "tel-country-code":
		p := strings.TrimSpace(a.Phone)
		if strings.HasPrefix(p, "+") {
			if i := strings.IndexAny(p, " -."); i > 0 {
				return p[:i]
			}
		}
		return ""
	}
	return ""
}

// SaveAddress adds a (when a.ID is empty or unknown) or replaces the
// address with a.ID. It returns the stored ID.
func (v *Vault) SaveAddress(a Address) (string, error) {
	a.sanitize()
	if a.IsEmpty() {
		return "", ErrInvalid
	}
	var id string
	err := v.mutate(func(p *payload) error {
		for i := range p.Addresses {
			if a.ID != "" && p.Addresses[i].ID == a.ID {
				a.Created, a.LastUsed, a.TimesUsed = p.Addresses[i].Created, p.Addresses[i].LastUsed, p.Addresses[i].TimesUsed
				p.Addresses[i] = a
				id = a.ID
				return nil
			}
		}
		for _, x := range p.Addresses {
			if sameAddress(x, a) {
				id = x.ID
				return nil
			}
		}
		if len(p.Addresses) >= MaxAddresses {
			return ErrTooMany
		}
		a.ID = newID()
		a.Created = v.now()
		p.Addresses = append(p.Addresses, a)
		id = a.ID
		return nil
	})
	return id, err
}

func sameAddress(a, b Address) bool {
	for _, f := range AddressFields {
		if !strings.EqualFold(a.Get(f.Key), b.Get(f.Key)) {
			return false
		}
	}
	return true
}

// DeleteAddress removes the address id.
func (v *Vault) DeleteAddress(id string) error {
	return v.mutate(func(p *payload) error {
		for i := range p.Addresses {
			if p.Addresses[i].ID == id {
				p.Addresses = append(p.Addresses[:i], p.Addresses[i+1:]...)
				return nil
			}
		}
		return ErrNotFound
	})
}

// MarkAddressUsed records that address id was filled.
func (v *Vault) MarkAddressUsed(id string) {
	_ = v.mutate(func(p *payload) error {
		for i := range p.Addresses {
			if p.Addresses[i].ID == id {
				p.Addresses[i].LastUsed = v.now()
				p.Addresses[i].TimesUsed++
				return nil
			}
		}
		return ErrNotFound
	})
}

// Addresses returns the saved addresses, most recently used first.
func (v *Vault) Addresses() []Address {
	v.mu.Lock()
	out := append([]Address(nil), v.d.Addresses...)
	v.mu.Unlock()
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].LastUsed.After(out[j-1].LastUsed); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// Address returns the address id.
func (v *Vault) Address(id string) (Address, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, a := range v.d.Addresses {
		if a.ID == id {
			return a, true
		}
	}
	return Address{}, false
}

// countryNames maps common ISO 3166-1 alpha-2 codes to English names
// (country-name fields; select lists use either).
var countryNames = map[string]string{
	"AR": "Argentina", "AT": "Austria", "AU": "Australia", "BE": "Belgium", "BR": "Brazil",
	"CA": "Canada", "CH": "Switzerland", "CL": "Chile", "CN": "China", "CO": "Colombia",
	"CZ": "Czechia", "DE": "Germany", "DK": "Denmark", "EG": "Egypt", "ES": "Spain",
	"FI": "Finland", "FR": "France", "GB": "United Kingdom", "GR": "Greece", "HK": "Hong Kong",
	"HU": "Hungary", "ID": "Indonesia", "IE": "Ireland", "IL": "Israel", "IN": "India",
	"IT": "Italy", "JP": "Japan", "KR": "South Korea", "LU": "Luxembourg", "MA": "Morocco",
	"MX": "Mexico", "MY": "Malaysia", "NG": "Nigeria", "NL": "Netherlands", "NO": "Norway",
	"NZ": "New Zealand", "PE": "Peru", "PH": "Philippines", "PL": "Poland", "PT": "Portugal",
	"RO": "Romania", "RU": "Russia", "SA": "Saudi Arabia", "SE": "Sweden", "SG": "Singapore",
	"TH": "Thailand", "TR": "Turkey", "TW": "Taiwan", "UA": "Ukraine", "US": "United States",
	"VN": "Vietnam", "ZA": "South Africa",
}

// CountryName returns the English name of an ISO country code ("" when
// unknown).
func CountryName(code string) string {
	if utf8.RuneCountInString(code) != 2 {
		return ""
	}
	return countryNames[strings.ToUpper(code)]
}

// CountryMatches reports whether a select option (value or text) denotes
// the address country (code or name).
func CountryMatches(country, option string) bool {
	country, option = strings.TrimSpace(country), strings.TrimSpace(option)
	if country == "" || option == "" {
		return false
	}
	if strings.EqualFold(country, option) {
		return true
	}
	if n := CountryName(country); n != "" && strings.EqualFold(n, option) {
		return true
	}
	if n := CountryName(option); n != "" && strings.EqualFold(n, country) {
		return true
	}
	return false
}
