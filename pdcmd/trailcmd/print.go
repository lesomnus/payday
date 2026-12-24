package trailcmd

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/lesomnus/xli"

	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/trail"
)

// acceptOf is the line that accepts what `v` found, but for who and why.
func acceptOf(v trail.Verified, full bool) string {
	s := "trail accept --of " + string(v.Digest)
	if full {
		s += " --full"
	}
	if slices.ContainsFunc(v.Findings, func(f trail.Finding) bool { return f.Kind == "behind" }) {
		s += " --restored <the checkpoint the backup holds>"
	}

	return s
}

func printVerified(cmd *xli.Command, v trail.Verified, full bool) {
	for _, f := range v.Findings {
		cmd.Printf("%s\n", f)
	}

	cmd.Printf("read: %d rows of the manifest, %d blobs of the archive", v.Rows, v.Blobs)
	if full {
		cmd.Printf(", %d of them whole", v.Hashed)
	}
	if v.Checkpoint > 0 {
		cmd.Printf("; compared with checkpoint %d", v.Checkpoint)
	}
	cmd.Printf("\n")

	for _, name := range slices.Sorted(maps.Keys(v.Heard)) {
		h := v.Heard[name]
		if h.K == 0 {
			cmd.Printf("heard by %s: nothing yet\n", name)
			continue
		}
		cmd.Printf("heard by %s: checkpoint %d, %s, at %s\n", name, h.K, h.Digest, h.At.UTC().Format(time.RFC3339))
	}
	for _, a := range v.Accepted {
		kinds := []string{}
		for _, k := range slices.Sorted(maps.Keys(a.Kinds)) {
			kinds = append(kinds, fmt.Sprintf("%d %s", a.Kinds[k], k))
		}
		if len(kinds) == 0 {
			kinds = append(kinds, "nothing")
		}
		cmd.Printf("accepted at checkpoint %d, %s, by %s: %s (%s)\n", a.Checkpoint, a.At.UTC().Format(time.RFC3339), a.By, a.Why, strings.Join(kinds, ", "))
	}

	cmd.Printf("digest: %s\n", v.Digest)
}

// rowsReport is a check of the rows as `trail rows -o json` writes it.
type rowsReport struct {
	Read          int `json:"read"`
	Matches       int `json:"matches"`
	BeforeDigests int `json:"before_digests"`
	Retired       int `json:"retired"`
	Archived      int `json:"archived"`
	Forgotten     int `json:"forgotten"`

	Findings []rowFinding `json:"findings"`

	// UnheldKeys is the fingerprints of the keys not held.
	UnheldKeys []string `json:"unheld_keys,omitempty"`

	// Unsealed is no finding, and is what an acceptance seals.
	Unsealed []rowOf `json:"unsealed"`

	Skipped []skipped `json:"skipped"`
	Digest  string    `json:"digest"`
}

type rowOf struct {
	Type string `json:"type"`
	Id   string `json:"id"`
}

type rowFinding struct {
	Kind string `json:"kind"`
	rowOf
}

type skipped struct {
	Type string `json:"type"`
	Why  string `json:"why"`
}

func reportOf(v audit.Rows) rowsReport {
	out := rowsReport{
		Read:          v.Read,
		Matches:       v.Matches,
		BeforeDigests: v.BeforeDigests,
		Retired:       v.Retired,
		Archived:      v.Archived,
		Forgotten:     v.Forgotten,
		Findings:      []rowFinding{},
		Unsealed:      []rowOf{},
		Skipped:       []skipped{},
		Digest:        v.Digest(),
	}

	of := func(v pdid.Id) rowOf { return rowOf{Type: v.Domain().String(), Id: v.String()} }
	// The words are the ones [audit.Rows.Digest] is taken over.
	for _, l := range []struct {
		kind string
		ids  []pdid.Id
	}{
		{"differs", v.Differs},
		{"forged", v.Forged},
		{"no-digest", v.NoDigest},
		{"not-on-trail", v.NotOnTrail},
		{"missing", v.Missing},
		{"key-not-held", v.KeyNotHeld},
	} {
		for _, id := range l.ids {
			out.Findings = append(out.Findings, rowFinding{l.kind, of(id)})
		}
	}
	for _, k := range v.Unheld {
		out.UnheldKeys = append(out.UnheldKeys, k.String())
	}
	for _, id := range v.Unsealed {
		out.Unsealed = append(out.Unsealed, of(id))
	}
	for _, s := range v.Skipped {
		out.Skipped = append(out.Skipped, skipped{s.Kind, s.Why})
	}

	return out
}

func printRows(cmd *xli.Command, r rowsReport) {
	for _, f := range r.Findings {
		cmd.Printf("%s %s %s\n", f.Kind, f.Type, f.Id)
	}
	for _, k := range r.UnheldKeys {
		cmd.Printf("a key not held: %s\n", k)
	}
	for _, v := range r.Unsealed {
		cmd.Printf("unsealed %s %s\n", v.Type, v.Id)
	}

	cmd.Printf("read: %d rows, %d of them against the archive; %d match, %d of them forgotten\n", r.Read, r.Archived, r.Matches, r.Forgotten)
	if r.BeforeDigests > 0 || r.Retired > 0 {
		cmd.Printf("nothing can be said of: %d from before digests began, %d under a key let go\n", r.BeforeDigests, r.Retired)
	}
	for _, s := range r.Skipped {
		cmd.Printf("not checked: %s, which is kept off the trail: %s\n", s.Type, s.Why)
	}
	if n := len(r.Unsealed); n > 0 {
		cmd.Printf("no finding, and vouched for by nothing: the personal fields of %d unsealed rows, until an acceptance seals them\n", n)
	}
	cmd.Printf("digest: %s\n", r.Digest)
}

// owingReport is what is owed as `trail owed -o json` writes it.
type owingReport struct {
	Erasures int       `json:"erasures"`
	Oldest   time.Time `json:"oldest,omitzero"`

	// Held is how many of them a legal hold keeps, by its tenant.
	Held map[string]int `json:"held"`
}

func owingOf(v trail.Owing) owingReport {
	out := owingReport{Erasures: v.Objects, Oldest: v.Oldest, Held: map[string]int{}}
	for id, n := range v.Held {
		out.Held[id.String()] = n
	}

	return out
}

func printOwing(cmd *xli.Command, r owingReport) {
	if r.Erasures == 0 {
		cmd.Printf("nothing is owed\n")
		return
	}

	cmd.Printf("%d erasures owed, the oldest since %s; the next pass does what no hold keeps\n", r.Erasures, r.Oldest.UTC().Format(time.RFC3339))
	for _, id := range slices.Sorted(maps.Keys(r.Held)) {
		cmd.Printf("held by tenant %s: %d\n", id, r.Held[id])
	}
}
