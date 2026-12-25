package backup

import (
	"strings"

	"browser/profile"
)

// Containers are the profile's container definitions and site
// assignments (profile.ContainerSet). A container's own data (its
// cookies and site storage) is not exported. Sites name their container
// by name, since container IDs are local to a profile.
type Containers struct {
	List  []ContainerDef  `json:"list"`
	Sites []ContainerSite `json:"sites,omitempty"`
}

// ContainerDef is one container.
type ContainerDef struct {
	Name  string `json:"name"`
	Color string `json:"color"`
}

// ContainerSite assigns a site to a container (by name).
type ContainerSite struct {
	Site      string `json:"site"`
	Container string `json:"container"`
}

// Caps of the containers section on import.
const (
	maxContainerDefs  = profile.MaxContainers
	maxContainerSites = profile.MaxContainerSites
	maxContainerText  = 512 // bytes of one name, colour or site
)

func collectContainers(cs *profile.ContainerSet) *Containers {
	out := &Containers{List: []ContainerDef{}}
	names := map[string]string{}
	for _, c := range cs.List() {
		names[c.ID] = c.Name
		out.List = append(out.List, ContainerDef{Name: c.Name, Color: c.Color})
	}
	for _, s := range cs.Sites() {
		if n, ok := names[s.ID]; ok {
			out.Sites = append(out.Sites, ContainerSite{Site: s.Site, Container: n})
		}
	}
	return out
}

func (c *Containers) valid() error {
	if len(c.List) > maxContainerDefs || len(c.Sites) > maxContainerSites {
		return ErrTooLarge
	}
	for _, d := range c.List {
		if len(d.Name) > maxContainerText || len(d.Color) > maxContainerText {
			return ErrTooLarge
		}
	}
	for _, s := range c.Sites {
		if len(s.Site) > maxContainerText || len(s.Container) > maxContainerText {
			return ErrTooLarge
		}
	}
	return nil
}

func containerKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// applyContainers adds the backup's containers to cs: a container of
// the same name (case ignored) is reused, others are created; then the
// site assignments are made. With replace a reused container takes the
// backup's colour and the sites the backup does not assign lose their
// assignment. Containers are never removed (that would delete their
// data). It returns the containers created and the sites assigned.
func applyContainers(cs *profile.ContainerSet, c *Containers, replace bool) (created, sites int, err error) {
	ids := map[string]string{}
	for _, x := range cs.List() {
		ids[containerKey(x.Name)] = x.ID
	}
	for _, d := range c.List {
		k := containerKey(d.Name)
		if id, ok := ids[k]; ok {
			if replace {
				if x, ok := cs.Get(id); ok && x.Color != d.Color {
					if e := cs.Update(id, x.Name, d.Color); e != nil && err == nil {
						err = e
					}
				}
			}
			continue
		}
		x, e := cs.Create(d.Name, d.Color)
		if e != nil {
			if err == nil {
				err = e
			}
			continue
		}
		ids[k] = x.ID
		created++
	}
	existing := map[string]bool{}
	if !replace {
		for _, s := range cs.Sites() {
			existing[s.Site] = true
		}
	}
	want := map[string]bool{}
	for _, s := range c.Sites {
		id, ok := ids[containerKey(s.Container)]
		site := profile.NormalizeSite(s.Site)
		if !ok || site == "" || want[site] || existing[site] {
			continue
		}
		want[site] = true
		if e := cs.Assign(site, id); e != nil {
			if err == nil {
				err = e
			}
			continue
		}
		sites++
	}
	if replace {
		for _, s := range cs.Sites() {
			if !want[s.Site] {
				if e := cs.Assign(s.Site, ""); e != nil && err == nil {
					err = e
				}
			}
		}
	}
	return created, sites, err
}
