package main

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/camfinc/stormo/pkg/contacts"
	"github.com/camfinc/stormo/pkg/instance"
	"github.com/camfinc/stormo/pkg/manifest"
)

// contactsUsage is `stormo contacts`' part of the usage (docs/whatsapp.md, "Contact keys").
const contactsUsage = `  contacts                               contacts.yaml: the keys agents see and write instead of phone numbers, and who may write to each`

// contactRow is a contact and the agents whose WhatsApp may write to it.
type contactRow struct {
	contacts.Contact
	Agents []string `json:"agents"`
}

// contactsCmd is `stormo contacts`: the instance's contacts.yaml, and who may write to each; then the
// numbers agents may write to that have no key (their agents see a guest name for them).
func contactsCmd(inst *instance.Instance, sub string) error {
	if sub != "" && sub != "list" {
		return errUsage
	}
	book, err := contacts.Load(inst.Root)
	if err != nil {
		return err
	}
	if book == nil {
		result([]contactRow{}, func(w io.Writer) {
			fmt.Fprintf(w, "no %s: agents see phone numbers (docs/whatsapp.md, \"Contact keys\")\n", contacts.File)
		})
		return nil
	}
	may := map[string][]string{}
	for _, id := range manifest.AgentIDs(inst.Root) {
		a, err := manifest.Load(inst.Root, id, inst.Names.Secret)
		if err != nil {
			return err
		}
		for _, ch := range a.Channels {
			if ch.Kind != "whatsapp" {
				continue
			}
			for _, addr := range slices.Concat(ch.AllowedUsers, ch.AllowedGroups) {
				if c := contacts.Canonical(addr); c != "" {
					may[c] = append(may[c], id)
				}
			}
		}
	}
	rows := []contactRow{}
	for _, c := range book.All() {
		rows = append(rows, contactRow{c, slices.Concat([]string{}, may[c.Address])})
		delete(may, c.Address)
	}
	for _, addr := range slices.Sorted(maps.Keys(may)) {
		rows = append(rows, contactRow{contacts.Contact{Address: addr, Group: strings.HasSuffix(addr, "@g.us")}, may[addr]})
	}
	result(rows, func(w io.Writer) {
		for _, r := range rows {
			key, who := r.Key, strings.Join(r.Agents, ", ")
			if key == "" {
				key = "(no key)"
			}
			if who == "" {
				who = "no agent"
			}
			fmt.Fprintf(w, "%-20s %-28s %s\n", key, r.Address, who)
		}
	})
	return nil
}
