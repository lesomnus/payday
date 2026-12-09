package asset

import (
	"context"
	"errors"
	"fmt"

	"github.com/lesomnus/flob"

	"github.com/lesomnus/payday/pdid"
)

// Erase takes the files `digests` of `tenant` out of the tenant's namespace
// and its inbox now, without the hold a comparison waits: what an app that
// forgets a person calls once the rows that referred to the person's files
// are erased or emptied (payday#416).
//
// It does not ask whether a row still refers to one. The store knows no
// database: the generated `pd.AssetErase` asks the rows first and passes
// over what one still refers to, and is what an app calls. A file erased
// here that a row still refers to is a row whose file downloads nothing, and
// that a comparison counts as lost.
//
// Gone is gone from both namespaces at once: nothing downloads it after this
// returns, and no claim finds it. The bytes go with the last namespace that
// held them on a memory store, and on a directory store as a rule; on any
// store, the reclaim of the pass after a hold has passed gives back what is
// left ([flob.Reclaimer]). A digest neither holds is no error. One that is not
// a digest is, and nothing is erased.
func (s *Store) Erase(ctx context.Context, tenant pdid.Id, digests ...string) error {
	if tenant.IsZero() {
		return errNoTenant
	}
	for _, d := range digests {
		if why := checkDigest(d); why != "" {
			return fmt.Errorf("asset: erase: %q %s", d, why)
		}
	}

	held, inbox := s.stores.Use(tenantNamespace(tenant)), s.stores.Use(inboxNamespace(tenant))
	for _, d := range digests {
		// The tenant's first: a download reads it, and an erase cut short
		// after it has left nothing anybody can reach.
		for _, st := range []flob.Store{held, inbox} {
			if err := st.Erase(ctx, flob.Digest(d)); err != nil {
				return fmt.Errorf("asset: erase %s: %w", d, err)
			}
		}
	}

	return nil
}

// Empty erases every file of `tenant`, in its namespace and in its inbox, and
// answers how many entries it erased: what an app calls as a tenant leaves.
// Neither namespace is listed afterwards ([flob.Namespacer]). The bytes go as
// [Store.Erase] says.
//
// An app that does not call it loses nothing by that: once the tenant's rows
// are gone, nothing refers to its files, and a comparison moves them out a
// hold after they were last claimed ([Store.Compare]).
func (s *Store) Empty(ctx context.Context, tenant pdid.Id) (int, error) {
	if tenant.IsZero() {
		return 0, errNoTenant
	}

	n := 0
	for _, ns := range []string{tenantNamespace(tenant), inboxNamespace(tenant)} {
		erased, err := s.empty(ctx, s.stores.Use(ns))
		n += erased
		if err != nil {
			return n, fmt.Errorf("asset: empty %s: %w", ns, err)
		}
	}

	return n, nil
}

func (s *Store) empty(ctx context.Context, st flob.Store) (int, error) {
	w, ok := flob.AsWalker(st)
	if !ok {
		return 0, errors.New("the flob store cannot walk a namespace, so what it holds cannot be found to erase")
	}

	// Walked whole before anything is erased, as an inbox is swept.
	var ds []flob.Digest
	for info, err := range w.Walk(ctx) {
		if err != nil {
			return 0, err
		}
		ds = append(ds, info.Digest())
	}

	n := 0
	for _, d := range ds {
		if err := st.Erase(ctx, d); err != nil {
			return n, err
		}
		n++
	}

	return n, nil
}
