package asset

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"
	"time"

	"github.com/lesomnus/flob"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// Ref is a file a row refers to: a digest, in the namespace of a tenant.
//
// A Ref of no tenant is a digest some row holds whose tenant could not be
// read -- a `ref` this server did not write ([RefOf]) -- and a comparison
// keeps that digest in every tenant rather than guess which one it is.
type Ref struct {
	Tenant pdid.Id
	Digest string
}

// RefOf is the file the stored asset `a` refers to, and whether it refers to
// one this server keeps.
//
// The tenant is read off `ref.url`, the two segments a claim wrote last --
// `<tenant>/<digest>` -- and not off the path the store serves under now: a
// row written before the path changed holds its file all the same.
//
// Nil, `embedded` and an asset that is neither refer to nothing, and are not
// ok with no error. A `ref` this server did not write -- a digest that is not
// one, a URL whose last two segments are not a tenant and that digest -- is
// not ok either, and the error says why, for a caller to count and log. It
// is never a reason to stop: one row an app wrote by hand is not every row.
// The Ref answered with it carries the digest and no tenant, which is what a
// comparison is handed to keep that digest wherever it is ([Store.Compare]).
func RefOf(a *pdpb.Asset) (Ref, bool, error) {
	if a == nil || !a.HasRef() {
		return Ref{}, false, nil
	}

	d := a.GetRef().GetDigest()
	r := Ref{Digest: d}
	if why := checkDigest(d); why != "" {
		return r, false, fmt.Errorf("ref.digest %s", why)
	}

	u := a.GetRef().GetUrl()
	rest, last, ok := cutLast(u)
	if !ok || last != d {
		return r, false, fmt.Errorf("ref.url %q does not end in the digest the row holds, so this server did not write it", u)
	}
	_, seg, ok := cutLast(rest)
	if !ok {
		return r, false, fmt.Errorf("ref.url %q names no tenant before the digest", u)
	}
	tenant, err := pdid.Parse(seg)
	if err != nil || tenant.IsZero() || tenant.String() != seg {
		return r, false, fmt.Errorf("ref.url %q names no tenant before the digest", u)
	}

	return Ref{Tenant: tenant, Digest: d}, true, nil
}

// cutLast is `s` before its last `/` and after it.
func cutLast(s string) (string, string, bool) {
	i := strings.LastIndexByte(s, '/')
	if i < 0 {
		return "", "", false
	}

	return s[:i], s[i+1:], true
}

// Compared is what one [Store.Compare] did.
type Compared struct {
	// Refs is how many files the rows refer to, each tenant's digest once
	// however many rows hold it.
	Refs int

	// Unplaced is how many of what the rows hold were not a file of a
	// tenant's ([RefOf]): each keeps its digest in every tenant.
	Unplaced int

	// Moved is how many files no row refers to were moved to their tenant's
	// inbox, where the inbox's sweep erases them a hold later.
	Moved int

	// Healed are the files a row refers to that were in the tenant's inbox
	// and not in its namespace, and are linked back: each was a file a row
	// referred to that could not be downloaded until now.
	Healed []Ref

	// Lost are the files a row refers to that are in neither.
	Lost []Ref
}

// held is the files the rows refer to, by tenant, each with whether the walk
// of its tenant's namespace found it there; and the digests a row holds
// whose tenant could not be read, which are kept in every tenant.
type held struct {
	by  map[pdid.Id]map[flob.Digest]bool
	any map[flob.Digest]bool
}

func (h *held) holds(tenant pdid.Id, d flob.Digest) bool {
	if h.any[d] {
		return true
	}
	_, ok := h.by[tenant][d]
	return ok
}

// Compare puts the files of every tenant beside what the rows refer to,
// `refs`, and takes away what nothing refers to (payday#416). It answers what
// it did. The store knows no database: what the rows refer to is the
// caller's to read, and to read whole.
//
//   - A file in a tenant's namespace that nothing in `refs` refers to, and
//     that the namespace last took longer than [Options.Hold] ago, is moved
//     to the tenant's inbox: linked there, and erased from the namespace.
//     Not erased: the inbox's sweep erases it a hold later ([Store.Sweep]),
//     and until then a pass that finds a row referring to it links it back.
//   - A file `refs` refers to that is not in the tenant's namespace and is in
//     its inbox is linked back -- healed. One that is in neither is lost, and
//     counted; nothing can be done about it here.
//
// A tenant no row belongs to any more is a tenant whose files nothing refers
// to, and its namespace is compared as any other's.
//
// # Why a file moves and is not erased
//
// Two things can make a file a row refers to look like one nothing does. A
// claim happens before the write that refers to the file commits, so a pass
// can read the rows between the two; and while a deployment rolls, a process
// of the build before may run the pass, knowing nothing of a column the new
// build added. Either way the file is in the inbox for a hold, and the next
// pass that reads a row referring to it puts it back. Erased, it would be a
// row referring to nothing, for good.
//
// # The order, which is what keeps a file
//
// `refs` is read to its end before any namespace is listed and before any
// file is touched. A sequence that fails, or a context that ends while it is
// read, is an error and nothing is moved: the files a comparison would take
// are the ones it did not read a row of, and a read cut short is every row it
// did not reach.
//
// Read first, so that a file claimed while the rows are read was taken by its
// namespace after the read began, which is within the hold. Every claim takes
// the file again ([Store.Claim]), so the hold counts from the last one, and a
// file a write is about to refer to is a file a claim has just taken. And
// read again, just before a file is moved: one claimed between the walk of its
// namespace and the move stays. A file claimed between that look and the
// erase is in the inbox when its row commits, and is healed by the next pass.
//
// # Two passes at once
//
// Two processes may compare the same store at the same time, a deployment's
// lease notwithstanding: one losing the lease mid-pass, two builds side by
// side. What the other did is not a failure here -- a file it moved first is
// gone from the namespace, one it healed first is there already -- and
// neither pass erases what the other is about to link: a move links into the
// inbox before it erases, and a heal links out of it.
//
// # What it costs
//
// The files the rows refer to are held in memory for the pass, each tenant's
// digest once: about 150 bytes each, a digest's 71 characters and a map's
// entry around them, so 15 MB for a hundred thousand distinct files. Rows
// that share a file share the entry. The namespaces are walked one at a time,
// and what a walk holds is the files of one tenant that are to be moved.
func (s *Store) Compare(ctx context.Context, refs iter.Seq2[Ref, error]) (Compared, error) {
	var out Compared

	ns, ok := flob.AsNamespacer(s.stores)
	if !ok {
		return out, errors.New("asset: compare: the flob stores cannot list their namespaces, so no tenant's files can be found to compare")
	}

	h := held{by: map[pdid.Id]map[flob.Digest]bool{}, any: map[flob.Digest]bool{}}
	for r, err := range refs {
		if err != nil {
			return Compared{}, fmt.Errorf("asset: compare: read what the rows refer to: %w", err)
		}

		d := flob.Digest(r.Digest)
		if r.Tenant.IsZero() || checkDigest(r.Digest) != "" {
			// Not a file of a tenant's: kept wherever its digest is, which
			// for one that is no digest at all is nowhere.
			out.Unplaced++
			h.any[d] = true
			continue
		}

		ds, ok := h.by[r.Tenant]
		if !ok {
			ds = map[flob.Digest]bool{}
			h.by[r.Tenant] = ds
		}
		if _, ok := ds[d]; !ok {
			ds[d] = false
			out.Refs++
		}
	}
	// A sequence that stopped because the context did, and said nothing, is
	// one that was cut short all the same.
	if err := ctx.Err(); err != nil {
		return Compared{}, fmt.Errorf("asset: compare: read what the rows refer to: %w", err)
	}

	// Listed whole before anything is moved, for the reason [Store.Sweep]
	// lists the inboxes whole.
	var tenants []pdid.Id
	for v, err := range ns.Namespaces(ctx) {
		if err != nil {
			return out, fmt.Errorf("asset: compare: list the namespaces: %w", err)
		}
		if t, ok := tenantOf(v); ok {
			tenants = append(tenants, t)
		}
	}

	before := s.now().Add(-s.hold)
	for _, t := range tenants {
		n, err := s.compareTenant(ctx, t, &h, before)
		out.Moved += n
		if err != nil {
			return out, fmt.Errorf("asset: compare: %s: %w", tenantNamespace(t), err)
		}
	}

	for t, ds := range h.by {
		for d, found := range ds {
			if found {
				continue
			}

			healed, lost, err := s.heal(ctx, t, d)
			if err != nil {
				return out, fmt.Errorf("asset: compare: heal %s in %s: %w", d, tenantNamespace(t), err)
			}
			switch {
			case healed:
				out.Healed = append(out.Healed, Ref{Tenant: t, Digest: string(d)})
			case lost:
				out.Lost = append(out.Lost, Ref{Tenant: t, Digest: string(d)})
			}
		}
	}

	return out, nil
}

// compareTenant moves what `h` does not hold of the namespace of `tenant`
// and its namespace last took before `before`, and marks in `h` what it
// found there. It answers how many it moved.
func (s *Store) compareTenant(ctx context.Context, tenant pdid.Id, h *held, before time.Time) (int, error) {
	st := s.stores.Use(tenantNamespace(tenant))
	w, ok := flob.AsWalker(st)
	if !ok {
		return 0, errors.New("the flob store cannot walk a namespace, so what a tenant holds cannot be found")
	}

	// Walked whole before anything is moved, as an inbox is swept.
	var old []flob.Digest
	for info, err := range w.Walk(ctx) {
		if err != nil {
			return 0, err
		}

		d := info.Digest()
		if h.holds(tenant, d) {
			if ds, ok := h.by[tenant]; ok {
				if _, ok := ds[d]; ok {
					ds[d] = true
				}
			}
			continue
		}

		added, err := info.Added(ctx)
		switch {
		case errors.Is(err, flob.ErrNotExist):
			// Gone since the walk found it: moved by another pass.
			continue
		case errors.Is(err, errors.ErrUnsupported):
			return 0, errors.New("the flob store does not say when an entry was added, so nothing can be told to have been let go long enough ago")
		case err != nil:
			return 0, err
		}
		if added.Before(before) {
			old = append(old, d)
		}
	}

	n := 0
	for _, d := range old {
		moved, err := s.move(ctx, tenant, d, before)
		if err != nil {
			return n, err
		}
		if moved {
			n++
		}
	}

	return n, nil
}

// unclaimedSince is whether the entry `d` of `st` was last taken before
// `before`: false for one that is not there, and for one a claim has taken
// since.
func unclaimedSince(ctx context.Context, st flob.Store, d flob.Digest, before time.Time) (bool, error) {
	info, err := st.Stat(ctx, d)
	if errors.Is(err, flob.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}

	added, err := info.Added(ctx)
	if errors.Is(err, flob.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}

	return added.Before(before), nil
}

// move moves `d` from the namespace of `tenant` to its inbox, if it is still
// there and was still last taken before `before`; and answers whether it did.
func (s *Store) move(ctx context.Context, tenant pdid.Id, d flob.Digest, before time.Time) (bool, error) {
	st := s.stores.Use(tenantNamespace(tenant))
	if ok, err := unclaimedSince(ctx, st, d, before); !ok || err != nil {
		// Moved by another pass, or claimed since the walk.
		return false, err
	}

	inbox := s.stores.Use(inboxNamespace(tenant))
	linker, ok := flob.AsLinker(inbox)
	if !ok {
		return false, errors.New("the flob store of this tenant's inbox cannot link")
	}

	// Into the inbox first, and out of the namespace only once it is there:
	// a file is never in neither.
	switch _, err := linker.Link(ctx, d, st); {
	case err == nil:
	case errors.Is(err, flob.ErrAlreadyExists):
		// Uploaded again, or moved by another pass a moment ahead of this
		// one. Taken again, so that the inbox keeps it a hold from now and
		// not from whenever the inbox took it first; and if the inbox's sweep
		// took it in the moment between, the file is left where it is, for
		// the next pass.
		switch err := refresh(ctx, inbox, d); {
		case err == nil:
		case errors.Is(err, flob.ErrNotExist):
			return false, nil
		default:
			return false, err
		}
	case errors.Is(err, flob.ErrNotExist):
		// Gone from the namespace: another pass moved it.
		return false, nil
	default:
		return false, err
	}

	// And once more just before the erase, which narrows a claim that
	// meets this move to the moment between this look and the erase; one
	// that falls in it is healed by the next pass.
	if ok, err := unclaimedSince(ctx, st, d, before); !ok || err != nil {
		return false, err
	}
	if err := st.Erase(ctx, d); err != nil {
		return false, err
	}

	return true, nil
}

// heal links `d` back into the namespace of `tenant` from its inbox when the
// namespace does not hold it, and answers whether it did; and whether the
// file is in neither.
func (s *Store) heal(ctx context.Context, tenant pdid.Id, d flob.Digest) (healed bool, lost bool, err error) {
	st := s.stores.Use(tenantNamespace(tenant))
	if _, err := st.Stat(ctx, d); err == nil {
		// Found by this look and not by the walk: taken since.
		return false, false, nil
	} else if !errors.Is(err, flob.ErrNotExist) {
		return false, false, err
	}

	linker, ok := flob.AsLinker(st)
	if !ok {
		return false, false, errors.New("the flob store of this tenant cannot link")
	}
	switch _, err := linker.Link(ctx, d, s.stores.Use(inboxNamespace(tenant))); {
	case err == nil:
		return true, false, nil
	case errors.Is(err, flob.ErrAlreadyExists):
		// Healed by another pass, or claimed, since the look.
		return false, false, nil
	case errors.Is(err, flob.ErrNotExist):
		return false, true, nil
	default:
		return false, false, err
	}
}

// refresh has `st` take `d` again, as far as [flob.Info.Added] says, with the
// labels it has: flob moves `Added` on a label and not on an Add of what it
// holds already, and a label replaces the labels.
func refresh(ctx context.Context, st flob.Store, d flob.Digest) error {
	info, err := st.Stat(ctx, d)
	if err != nil {
		return err
	}
	labels, err := info.Labels(ctx)
	if err != nil {
		return err
	}

	return st.Label(ctx, d, labels)
}

// Tidied is what one [Store.Tidy] did.
type Tidied struct {
	Compared

	// Compares is whether the pass compared: whether it was handed what the
	// rows refer to.
	Compares bool

	// Swept is how many uploads the inboxes' sweep erased.
	Swept int
}

// Tidy is a pass over the files: [Store.Compare] against `refs`, and then
// [Store.Sweep]. Nil `refs` is a pass that does not compare, and only sweeps
// the inboxes: a store whose rows nobody can read for it.
//
// A comparison that fails is the end of the pass, and the inboxes are not
// swept. A file moved by an earlier pass waits in an inbox to be healed, and
// a pass that could not read the rows is one that could not heal it; sweeping
// anyway would erase it on the strength of a judgement this pass could not
// make.
func (s *Store) Tidy(ctx context.Context, refs iter.Seq2[Ref, error]) (Tidied, error) {
	var out Tidied
	if refs != nil {
		out.Compares = true
		c, err := s.Compare(ctx, refs)
		out.Compared = c
		if err != nil {
			return out, err
		}
	}

	n, err := s.Sweep(ctx)
	out.Swept = n

	return out, err
}
