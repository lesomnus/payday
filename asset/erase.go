package asset

import (
	"context"
	"errors"
	"fmt"

	"github.com/lesomnus/flob"

	"github.com/lesomnus/payday/pdid"
)

// Erase takes the files `digests` out of the namespace of `tenant` now: what
// an app that forgets a person calls once the rows that referred to the
// person's files are erased or emptied (payday#416).
//
// It does not ask whether a row still refers to one. The store knows no
// database: the generated `pd.AssetErase` asks the rows first and passes
// over what one still refers to, and is what an app calls. A file erased
// here that a row still refers to is a row whose file downloads nothing.
//
// Gone is gone from the namespace at once: nothing downloads it from there
// after this returns, and no claim for the tenant finds it -- an upload of the
// tenant's straight to a bucket that no row claimed is erased with it. What
// was handed out before is not taken back: a URL signed for a download serves
// the file, and one signed for an upload takes the same bytes again, until
// each expires ([Options.RedirectTTL], [Options.UploadTTL]). The bytes go with
// the last namespace that held them on a memory store, and on a directory
// store as a rule; on any store, the store's reclaim gives back what is left
// ([flob.Reclaimer]), which the operator runs. A digest the namespace does
// not hold is no error. One that is not a digest is, and nothing is erased.
func (s *Store) Erase(ctx context.Context, tenant pdid.Id, digests ...string) error {
	if tenant.IsZero() {
		return errNoTenant
	}
	for _, d := range digests {
		if why := checkDigest(d); why != "" {
			return fmt.Errorf("asset: erase: %q %s", d, why)
		}
	}

	held := s.stores.Use(NamespaceOf(tenant))
	for _, d := range digests {
		if err := held.Erase(ctx, flob.Digest(d)); err != nil {
			return fmt.Errorf("asset: erase %s: %w", d, err)
		}
	}

	return nil
}

// Empty erases every file in the namespace of `tenant`, and answers how many
// it erased: what an app calls as a tenant leaves. The namespace is not
// listed afterwards ([flob.Namespacer]). The bytes go as [Store.Erase] says.
// What was uploaded straight to a bucket and claimed by no row goes too, and is
// not in the count, being no file of the namespace's yet.
//
// An app that does not call it keeps the tenant's files after its rows are
// gone: nothing here removes a file nothing refers to.
func (s *Store) Empty(ctx context.Context, tenant pdid.Id) (int, error) {
	if tenant.IsZero() {
		return 0, errNoTenant
	}

	ns := NamespaceOf(tenant)
	n, err := s.empty(ctx, s.stores.Use(ns))
	if err != nil {
		return n, fmt.Errorf("asset: empty %s: %w", ns, err)
	}

	return n, nil
}

func (s *Store) empty(ctx context.Context, st flob.Store) (int, error) {
	w, ok := flob.AsWalker(st)
	if !ok {
		return 0, errors.New("the flob store cannot walk a namespace, so what it holds cannot be found to erase")
	}

	// First what no walk lists: the uploads straight to a bucket that no row
	// claimed. Before the walk, so that what a claim took in until now is in
	// the namespace for it to find, and what one looks for from now on is gone.
	if u, ok := flob.AsNamespaceUploader(st); ok {
		if err := u.DropUploads(ctx); err != nil {
			return 0, err
		}
	}

	// Walked whole before anything is erased: a walk that changes under its
	// reader promises nothing about what it then yields.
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
