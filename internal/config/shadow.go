package config

// A directory can hold both kinds of configuration file: copher.jsonc, written by hand
// with comments, and copher.json, written by /connect and the desktop panel. Load reads
// the .jsonc first and the .json after it, and deepMerge lets the later file win every
// key the two share — which is the right rule for a program-owned file and a silent one
// for a person who just edited the hand-written copy and saw nothing happen. These
// warnings name each key lost that way, so the layering says out loud what it did.
//
// Only sibling files in the same directory are compared. A project file overriding a
// global one is the layering working as designed, and reporting it would bury the case
// this is about.

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// shadowWarnings compares one hand-authored file against the JSON file beside it, in the
// order Load merged them. A key only one of them declares is not a problem: it survives
// untouched. A key both declare costs the .jsonc its value, and that is what is reported.
func shadowWarnings(handPath string, hand map[string]any, progPath string, prog map[string]any) []string {
	var out []string
	var walk func(prefix string, h, p map[string]any)
	walk = func(prefix string, h, p map[string]any) {
		for _, k := range sharedKeys(h, p) {
			hv, pv := h[k], p[k]
			if pv == nil {
				// deepMerge skips a null in the later file, so the hand-written value
				// is what stands, and nothing was taken from it.
				continue
			}
			path := k
			if prefix != "" {
				path = prefix + "/" + k
			}
			hm, hoc := hv.(map[string]any)
			pm, poc := pv.(map[string]any)
			if hoc && poc {
				walk(path, hm, pm)
				continue
			}
			if hoc != poc || !sameValue(hv, pv) {
				out = append(out, fmt.Sprintf(
					"配置项 %q 同时定义在 %s 和 %s：%s 后加载，它的值生效，%s 里的这一份不起作用 — 两处保留一份即可",
					path, handPath, progPath, progPath, handPath))
			}
		}
	}
	walk("", hand, prog)
	return out
}

// sharedKeys lists, in a stable order, the keys both files declare, so two runs over the
// same pair of files report the same thing in the same order.
func sharedKeys(h, p map[string]any) []string {
	var out []string
	for k := range h {
		if _, ok := p[k]; ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// sameValue compares two configured values the way the merge does — by what ends up in
// the file rather than by how it was typed. A list is compared without regard to order,
// because a hand-written model list that merely puts the same models in another order
// loses nothing when the later file replaces it.
func sameValue(a, b any) bool {
	as, aok := a.([]any)
	bs, bok := b.([]any)
	if aok && bok {
		xa, xb := canonicalList(as), canonicalList(bs)
		return strings.Join(xa, "\x00") == strings.Join(xb, "\x00")
	}
	ca, err := json.Marshal(a)
	if err != nil {
		return false
	}
	cb, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return string(ca) == string(cb)
}

func canonicalList(items []any) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		b, err := json.Marshal(it)
		if err != nil {
			continue
		}
		out = append(out, string(b))
	}
	sort.Strings(out)
	return out
}

// cloneMap copies a parsed file out of the merge's reach. deepMerge stores the maps it
// is handed inside the config it builds and then writes each later file into those very
// maps, so a comparison that kept the original would compare the merged result with
// itself and find nothing missing.
func cloneMap(m map[string]any) map[string]any {
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil
	}
	return out
}
