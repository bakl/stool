package core

import (
	"encoding/json"

	"github.com/bakl/stool/internal/gitsync"
	"github.com/bakl/stool/internal/store"
)

// ProjectFingerprint is the serialized form used to detect "changed since
// last sync". It is the FULL project JSON, so it doubles as the merge base
// (see ParseFingerprint).
func ProjectFingerprint(p *store.Project) string {
	b, _ := json.Marshal(p)
	return string(b)
}

// ParseFingerprint turns a stored fingerprint back into a project, for use
// as the three-way merge base. Nil when there is no usable base.
func ParseFingerprint(fp string) *store.Project {
	if fp == "" {
		return nil
	}
	var p store.Project
	if json.Unmarshal([]byte(fp), &p) != nil {
		return nil
	}
	return &p
}

// MergeStores folds disk into mem without losing either side. Each project
// is three-way merged with base (fingerprints of the last state memory and
// disk agreed on) as the ancestor, so deletions made elsewhere propagate (a
// union would resurrect them), and projects deleted elsewhere disappear
// unless they were edited here meanwhile. Only mem is modified; returns
// whether it changed.
func MergeStores(base map[string]string, mem, disk *store.Store) bool {
	changed := false

	// Projects present on disk: merge or append.
	for i := range disk.Projects {
		dp := &disk.Projects[i]
		b := ParseFingerprint(base[dp.Name])
		if p := mem.FindProject(dp.Name); p != nil {
			merged := gitsync.MergeProjects3(b, p, dp)
			if ProjectFingerprint(merged) != ProjectFingerprint(p) {
				*p = *merged
				changed = true
			}
		} else if b == nil {
			// Unknown here and absent from the base → added elsewhere.
			mem.Projects = append(mem.Projects, *dp)
			changed = true
		}
		// else: it was in the base and the user deleted it here — the local
		// deletion wins.
	}

	// Projects we have that disk lacks: deleted elsewhere, unless they're
	// local additions or were edited here since the base.
	kept := mem.Projects[:0]
	for i := range mem.Projects {
		p := &mem.Projects[i]
		if disk.FindProject(p.Name) != nil {
			kept = append(kept, *p)
			continue
		}
		baseFP, inBase := base[p.Name]
		if !inBase || ProjectFingerprint(p) != baseFP {
			kept = append(kept, *p) // local addition or locally edited — keep
			continue
		}
		changed = true // unchanged since the base + gone from disk → drop
	}
	mem.Projects = kept
	return changed
}
