package model

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"claude-howlong/internal/rates"
)

// claudeFamilies are the model lines that keep their name from one version to the next.
var claudeFamilies = []string{"opus", "sonnet", "haiku", "fable", "mythos"}

// modelID splits a model name into its family and version: "claude-sonnet-5-6" is ("sonnet", [5 6]),
// "claude-3-5-sonnet-20241022" is ("sonnet", [3 5]), "gpt-5.1-codex" is ("gpt codex", [5 1]). Release dates and a
// bracketed suffix such as "[1m]" are not part of the version.
func modelID(name string) (family string, version []int) {
	name = strings.ToLower(name)
	if i := strings.IndexByte(name, '['); i >= 0 {
		name = name[:i]
	}
	var words []string
	for _, t := range strings.FieldsFunc(name, func(c rune) bool { return strings.ContainsRune("-._/: ", c) }) {
		if n, err := strconv.Atoi(t); err == nil {
			if n < 1000 { // a longer number is a release date
				version = append(version, n)
			}
			continue
		}
		words = append(words, t)
	}
	for _, f := range claudeFamilies {
		if slices.Contains(words, f) {
			return f, version
		}
	}
	return strings.Join(words, " "), version
}

// known says whether the name is surely a model, so that another model's speed may stand in for it. Anything else
// (a typo, say) is an error.
func known(wanted, family string) bool {
	w := strings.ToLower(wanted)
	return slices.Contains(claudeFamilies, family) || strings.HasPrefix(w, "claude-") || strings.HasPrefix(w, "gpt-")
}

// PickModel returns the calibrated model to time `wanted` with. A full name ("claude-sonnet-5-6") takes the rates
// of that version; an alias ("sonnet") takes the matching model with the most measured turns.
//
// A model too new to have been measured borrows the rates of the closest one: the newest older version of its
// family, else the oldest newer one, else the most measured model of all. note then says so; it is empty when the
// rates are the model's own.
func PickModel(r *rates.Rates, wanted string) (name string, mr *rates.ModelRates, note string, err error) {
	names := make([]string, 0, len(r.Models))
	for n := range r.Models {
		names = append(names, n)
	}
	sort.Strings(names)
	most := func(match func(string) bool) string {
		best := ""
		for _, n := range names {
			if match(n) && (best == "" || r.Models[n].Turns > r.Models[best].Turns) {
				best = n
			}
		}
		return best
	}

	family, version := modelID(wanted)
	var own string
	if len(version) == 0 {
		own = most(func(n string) bool { return strings.Contains(strings.ToLower(n), strings.ToLower(wanted)) })
	} else {
		own = most(func(n string) bool {
			f, v := modelID(n)
			return f == family && slices.Equal(v, version)
		})
	}
	if own != "" {
		return own, r.Models[own], "", nil
	}

	if len(names) == 0 || !known(wanted, family) {
		avail := strings.Join(names, ", ")
		if avail == "" {
			avail = "none"
		}
		return "", nil, "", fmt.Errorf("no calibrated model matches '%s'. Available: %s", wanted, avail)
	}

	// The closest version of the same family.
	var older, newer []int
	olderName, newerName := "", ""
	for _, n := range names {
		f, v := modelID(n)
		if f != family {
			continue
		}
		switch {
		case slices.Compare(v, version) <= 0:
			if olderName == "" || slices.Compare(v, older) > 0 {
				older, olderName = v, n
			}
		case newerName == "" || slices.Compare(v, newer) < 0:
			newer, newerName = v, n
		}
	}
	stand, other := olderName, ""
	if stand == "" {
		stand = newerName
	}
	if stand == "" {
		stand, other = most(func(string) bool { return true }), " (another model family)"
	}
	note = fmt.Sprintf("no measured turns for %s yet, so the speed of %s%s was used; its own rates take over once "+
		"%d of its turns are measured", wanted, stand, other, rates.MinModelTurns)
	return stand, r.Models[stand], note, nil
}
