package httpserver

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strconv"

	"github.com/ncode/dans/api"
	"github.com/ncode/dans/internal/axfr"
	"github.com/ncode/dans/internal/database"
)

type axfrState struct {
	Zone     string
	ID       string
	Groups   []database.AXFRSourceGroup
	Owned    []database.AXFROwnedSource
	Live     []string
	retained map[string]bool
}

type axfrPlan struct {
	view   api.AXFRZone
	delta  api.AXFRDelta
	values []string
	owned  map[string]string
}

func axfrDigest(value any) string {
	encoded, _ := json.Marshal(value)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func sourceKey(value string) string {
	if source, ok := axfr.Canonical(value); ok {
		return source
	}
	return value
}

func (state axfrState) plan() axfrPlan {
	p := axfrPlan{
		view:   api.AXFRZone{Zone: state.Zone, Groups: []api.AXFRGroup{}, Sources: []api.AXFRSource{}},
		delta:  api.AXFRDelta{Zone: state.Zone, Add: []string{}, Remove: []string{}, Retained: []string{}, Unmanaged: []string{}},
		values: []string{}, owned: make(map[string]string),
	}
	wanted := make(map[string][]string)
	for _, g := range state.Groups {
		p.view.Groups = append(p.view.Groups, axfrGroup(g))
		for _, value := range g.Sources {
			wanted[value] = append(wanted[value], g.Name)
		}
		if g.AutoNS {
			wanted[axfr.AutoNS] = append(wanted[axfr.AutoNS], g.Name)
		}
	}
	// Own at most one exact occurrence. Equivalent upstream spellings and
	// duplicates are not evidence that DANS wrote them.
	owned := make(map[string]string)
	for _, row := range state.Owned {
		owned[row.RawValue] = row.Source
	}
	present := make(map[string]bool)
	snapshot := axfrDigest(state)
	for i, value := range state.Live {
		key := sourceKey(value)
		groups := wanted[key]
		item := api.AXFRSource{Value: value, Groups: append([]string{}, groups...), Status: "present"}
		_, managed := owned[value]
		delete(owned, value)
		if !managed {
			id := axfrDigest(snapshot + ":" + strconv.Itoa(i))
			item.Unmanaged, item.RemoveId = true, &id
			p.delta.Unmanaged = append(p.delta.Unmanaged, value)
		} else if len(groups) == 0 {
			item.Status = "obsolete"
			p.delta.Remove = append(p.delta.Remove, value)
		} else {
			p.owned[key] = value
		}
		p.view.Sources = append(p.view.Sources, item)
		if item.Status != "obsolete" {
			p.values = append(p.values, value)
			if len(groups) > 1 || !managed && len(groups) > 0 || state.retained[key] {
				p.delta.Retained = append(p.delta.Retained, value)
			}
			present[key] = true
		}
	}
	for _, key := range slices.Sorted(maps.Keys(wanted)) {
		if !present[key] {
			p.view.Sources = append(p.view.Sources, api.AXFRSource{Value: key, Groups: wanted[key], Status: "missing"})
			p.delta.Add = append(p.delta.Add, key)
			p.owned[key] = key
			p.values = append(p.values, key)
		}
	}
	return p
}
