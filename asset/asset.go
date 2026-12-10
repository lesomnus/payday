// Package asset keeps the files rows refer to: the bytes in a flob store, and
// on the row a [pdpb.Asset] naming them by digest.
//
// # The flow
//
// A client uploads a file over HTTP ([Store.Upload]) and is answered with its
// digest. It then writes a row whose request carries that digest, and whoever
// handles the write hands the request's asset to [Store.Claim], with the tenant
// the row belongs to; what Claim answers is what the row keeps. The file is
// downloaded by the URL that answer carries ([Store.Open]). A file uploaded and
// never claimed is erased after a while ([Store.Sweep]).
//
// The bytes never travel through an RPC. A message is held whole in memory,
// capped at the server's message size and a third larger again as a browser's
// JSON, and a client that has to send a file in one is a client that has been
// given the wrong door. `embedded` is the exception, for a file small enough
// that a second request costs more than the bytes do, and its limit is what
// keeps it from becoming the door again.
//
// # Two namespaces a tenant
//
// What a tenant's rows refer to is in one namespace, and what has been uploaded
// for it and not yet referred to is in another, its inbox. Open reads the first
// and only the first, so an upload is not something anybody can download until
// a row has claimed it: the upload is not a way of handing a file to whoever
// has the digest. And Sweep reads the inboxes and only the inboxes, so erasing
// what nobody claimed is a walk of what was uploaded and never of the rows.
//
// A claim links the inbox's entry into the tenant's namespace. A link reads and
// copies nothing -- flob keeps one copy of the bytes however many namespaces
// hold them -- so a claim costs the same for a file of a gigabyte as of a byte.
//
// The tenant is always the one the row belongs to, and never the caller's: one
// call may see several tenants and write a row in any of them. So an upload
// says which tenant's inbox it goes to, and a claim looks in that tenant's and
// in no other. A digest uploaded for one tenant is, to every other, a digest
// nothing was uploaded under -- even when that tenant holds the same bytes from
// an upload of its own.
//
// # A file nothing refers to
//
// A row lets go of a file when it is erased for good, or its field is changed
// or cleared, and a claim whose write then failed leaves a file no row ever
// referred to. Nothing on the write path knows: rows of one tenant share a
// file, so no row's letting go is the file's end, and nothing that runs after
// a write commits could be trusted to see every write. So a pass compares
// instead ([Store.Compare]): it is handed what the rows refer to, `(tenant,
// digest)`, read by the caller -- the generated `pd.AssetRefs`, from every
// column that is a `payday.Asset` -- and moves what a tenant holds and nothing
// refers to into the tenant's inbox, once the tenant last took it longer than
// a hold ago. The inbox's sweep erases it a hold later. A file a row refers to
// that is found in the inbox is linked back on the way.
//
// What it costs is the files the rows refer to, held in memory for the pass:
// about 150 bytes for each distinct `(tenant, digest)`, and nothing more for
// a row that shares one, so 15 MB for a hundred thousand rows of a file each.
// Read again from the rows on every pass rather than kept as a table beside
// them, which every write -- an app's own and the generated ones -- would have
// to keep in the same transaction to be believed.
//
// An app that has to be rid of files now and not a hold from now erases them
// ([Store.Erase], through the generated `pd.AssetErase`), or empties a tenant
// that leaves ([Store.Empty]).
//
// # Placing a refusal
//
// A refusal of Claim names its field relative to the asset, and a caller puts
// it under its own with [At] rather than `pderr.At`, which leaves the
// FailedPrecondition of a digest nothing was uploaded under where it was.
//
// # Over HTTP
//
// [Handler] is the door the bytes come in and go out by: an upload and a
// download, each a call of a method of its own ([MethodUpload],
// [MethodDownload]) through the app's own interceptors, which admit it, with
// the bytes moved once they have. It is the one part of this package that
// knows who is calling, and it asks only which tenants the call may see.
//
// # What it does not know
//
// Configuration, and anything of who is calling outside its handler. The
// tenant is an argument to the store because who may name which tenant is a
// question for the layers in front, which know who is calling; the store
// knows where the bytes are.
package asset

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/lesomnus/flob"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/pdpb"
)

// What a [Store] is given when [Options] says nothing.
const (
	// DefaultPath is where the files are served, and so the start of every
	// `ref.url`.
	DefaultPath = "/assets/"

	// DefaultUploadLimit is the most one upload may be, in bytes: 64 MiB.
	DefaultUploadLimit int64 = 64 << 20

	// DefaultEmbeddedLimit is the most `embedded` may be, in bytes: 64 KiB.
	// Small on purpose: see the package comment.
	DefaultEmbeddedLimit int64 = 64 << 10

	// DefaultHold is how long an upload waits to be claimed before
	// [Store.Sweep] erases it.
	DefaultHold = 24 * time.Hour
)

// Options is how a [Store] is set up. The zero value of each field, or a
// negative one, is its default.
type Options struct {
	// Path is the URL path the files are served under, from the root of the
	// server's HTTP address: it begins and ends with a `/`. Every `ref.url` a
	// claim answers with is written from it, so it is the same path the
	// handler serving them is mounted at.
	Path string

	// UploadLimit is the most one upload may be, in bytes.
	UploadLimit int64

	// EmbeddedLimit is the most a claim stores out of `embedded`, in bytes.
	EmbeddedLimit int64

	// Hold is how long an upload waits to be claimed, counted from the last
	// time it was uploaded; how long a file of a tenant's that no row refers
	// to is kept, counted from the last time it was claimed; and the grace a
	// reclaim gives bytes nothing refers to. One for the three, so that what
	// keeps a file is one length to hold longer than anything that could
	// race it -- a write between its claim and its commit, two builds side
	// by side.
	Hold time.Duration

	// Now is the clock [Store.Sweep] and [Store.Compare] read; nil is the
	// wall's. What a store says it took a file at is the store's own.
	Now func() time.Time
}

// Store is where the files of every tenant are kept, on a [flob.Stores].
//
// It is safe for concurrent use, as far as the flob stores it is built on are.
type Store struct {
	stores   flob.Stores
	path     string
	upload   int64
	embedded int64
	hold     time.Duration
	now      func() time.Time
}

// New answers with a Store on `stores`.
//
// It refuses stores that cannot link one namespace's entry into another, which
// a claim is made of. Found here rather than at the first claim, which is
// found in production: flob's HTTP stores cannot, and its directory, memory
// and S3 stores can.
func New(stores flob.Stores, o Options) (*Store, error) {
	if stores == nil {
		return nil, errors.New("asset: no flob stores to keep the files in")
	}

	s := &Store{
		stores:   stores,
		path:     o.Path,
		upload:   o.UploadLimit,
		embedded: o.EmbeddedLimit,
		hold:     o.Hold,
		now:      o.Now,
	}
	if s.path == "" {
		s.path = DefaultPath
	}
	if s.upload <= 0 {
		s.upload = DefaultUploadLimit
	}
	if s.embedded <= 0 {
		s.embedded = DefaultEmbeddedLimit
	}
	if s.hold <= 0 {
		s.hold = DefaultHold
	}
	if s.now == nil {
		s.now = time.Now
	}

	if !strings.HasPrefix(s.path, "/") || !strings.HasSuffix(s.path, "/") {
		return nil, fmt.Errorf("asset: path %q: it begins and ends with a `/`, so that a URL is the path, the tenant and the digest", s.path)
	}
	if _, ok := flob.AsLinker(s.stores.Use(tenantNamespace(pdid.Nil))); !ok {
		return nil, errors.New("asset: the flob stores cannot link an entry from one namespace into another, and a claim is that link")
	}

	return s, nil
}

// Path is where the files are served: what [Options.Path] said, or
// [DefaultPath].
func (s *Store) Path() string { return s.path }

// UploadLimit is the most one upload may be, in bytes. A handler refuses a
// request whose `Content-Length` says more before reading any of it; [Store.Upload]
// holds to it whatever the request said.
func (s *Store) UploadLimit() int64 { return s.upload }

// Init makes what the files are kept in, where that has to be made before the
// first is: the tables of a store in a database (flob's `SqlStores`,
// `assets.database`), made if they are not there and refused if they are of a
// layout the store does not know. A store that needs nothing made -- a
// directory, a bucket, memory -- answers nil.
//
// It is not done by [New], which runs in every process an app starts: it is
// done where the app makes its own tables, and under the same conditions, so
// that a deployment whose serving process may not create a table does not
// have one created by its files. It may run any number of times, from several
// processes at once.
func (s *Store) Init(ctx context.Context) error {
	v, ok := s.stores.(interface{ Init(context.Context) error })
	if !ok {
		return nil
	}
	if err := v.Init(ctx); err != nil {
		return fmt.Errorf("assets: %w", err)
	}

	return nil
}

// Check is [Store.Init] asked rather than done: whether what the files are
// kept in has been made, and is of the layout this build knows. It writes
// nothing and takes no lock, so a process that may not create a table can ask
// it as it starts, and refuse to serve rather than fail at the first upload.
// A store that needs nothing made -- a directory, a bucket, memory -- is asked
// nothing and answers nil, and so does a nil store, an app's that keeps no
// files: the check sits in a chain of the app's own, where an `if` around it
// would be the one link that reads differently.
//
// Tables that are not there, or not this build's, are an error that is
// [flob.ErrSqlNotInitialized] and says what makes them: the app's own
// migration, which calls [Store.Init]. A database that could not be asked is
// returned as it failed, and is not that.
func (s *Store) Check(ctx context.Context) error {
	if s == nil {
		return nil
	}

	v, ok := s.stores.(interface{ Check(context.Context) error })
	if !ok {
		return nil
	}

	err := v.Check(ctx)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, flob.ErrSqlNotInitialized):
		return fmt.Errorf("assets: the files' tables are not this build's (%w); the app's own migration makes them: `init`, or `serve` with `db.migrate: true`", err)
	default:
		return fmt.Errorf("assets: %w", err)
	}
}

// The two namespaces of a tenant; see the package comment.
//
// Both are a prefix and the tenant's identifier, and the identifier is a
// [pdid.Id]'s string -- hexadecimal and dashes -- so neither prefix can be
// spelt by one, and no tenant names a namespace of the other family. The
// tenant's own has a prefix as well, rather than being the identifier alone as
// the trail's archive names its namespaces: on a flob store that is also the
// archive, a bare identifier would make the tenant's audit chunks files to
// download by digest.
const (
	tenantPrefix = "asset-"
	inboxPrefix  = "inbox-"
)

func tenantNamespace(tenant pdid.Id) string { return tenantPrefix + tenant.String() }
func inboxNamespace(tenant pdid.Id) string  { return inboxPrefix + tenant.String() }

// inboxOf is the tenant whose inbox `ns` is, and whether it is one: a
// namespace that does not read back as exactly what [inboxNamespace] writes is
// somebody else's, and nothing here erases it.
func inboxOf(ns string) (pdid.Id, bool) {
	return namespaceOf(ns, inboxPrefix)
}

// tenantOf is the tenant whose own namespace `ns` is, and whether it is one,
// by the rule [inboxOf] reads an inbox by: a comparison moves nothing out of
// a namespace that is not exactly one this package writes.
func tenantOf(ns string) (pdid.Id, bool) {
	return namespaceOf(ns, tenantPrefix)
}

func namespaceOf(ns string, prefix string) (pdid.Id, bool) {
	rest, ok := strings.CutPrefix(ns, prefix)
	if !ok {
		return pdid.Nil, false
	}
	id, err := pdid.Parse(rest)
	if err != nil || id.IsZero() || prefix+id.String() != ns {
		return pdid.Nil, false
	}

	return id, true
}

// URL is where the file `digest` of `tenant` is downloaded from: the path,
// the tenant and the digest. Relative to the server's HTTP address, which the
// server does not know -- a client resolves it against the address it reached
// the server by.
func (s *Store) URL(tenant pdid.Id, digest string) string {
	return s.path + tenant.String() + "/" + digest
}

// Upload stores what `r` reads in the inbox of `tenant`, and answers with its
// digest and size -- and no URL, since nobody can download it until a row has
// claimed it -- and whether it is new.
//
// More than [Store.UploadLimit] is [ErrTooLarge], and nothing of it is kept.
// Bytes the inbox already holds are the same answer, not new, and the wait
// for a claim starts again: an upload done twice is not erased a day after the
// first.
func (s *Store) Upload(ctx context.Context, tenant pdid.Id, r io.Reader) (*pdpb.Asset, bool, error) {
	if tenant.IsZero() {
		return nil, false, errNoTenant
	}

	inbox := s.stores.Use(inboxNamespace(tenant))
	m, err := inbox.Add(ctx, flob.Meta{}, &limited{r: r, left: s.upload})
	created := err == nil
	switch {
	case err == nil:
	case errors.Is(err, ErrTooLarge), errors.Is(err, flob.ErrBlobTooLarge):
		// The store's own limit is the upload's too, where it has one: a
		// store in a database takes no more than `assets.max_upload_size`,
		// and is handed the byte past it that tells a file of exactly the
		// limit from a longer one. What it counts first is the same refusal.
		return nil, false, &tooLarge{limit: s.upload}

	case errors.Is(err, flob.ErrAlreadyExists):
		// flob does not move `Added` for a digest it already holds, and a
		// label does.
		if err := refresh(ctx, inbox, m.Digest); err != nil {
			if errors.Is(err, flob.ErrNotExist) {
				// Swept between the two, which takes an upload a whole hold
				// old being sent again at the moment of the sweep. Answering
				// with a digest nothing holds would send the client to a
				// claim that fails, so it is told to send it again now.
				return nil, false, status.Error(codes.Aborted, "the upload met its own expiry; send it again")
			}
			return nil, false, failed(ctx, err)
		}

	default:
		return nil, false, failed(ctx, err)
	}

	info, err := inbox.Stat(ctx, m.Digest)
	if err != nil {
		return nil, false, failed(ctx, err)
	}
	size, err := info.Size(ctx)
	if err != nil {
		return nil, false, failed(ctx, err)
	}

	return pdpb.Asset_builder{
		Ref: pdpb.Asset_Ref_builder{
			Digest: string(m.Digest),
			Size:   size,
		}.Build(),
	}.Build(), created, nil
}

// limited reads at most `left` bytes of `r`, and answers [ErrTooLarge] when
// `r` has more.
//
// Rather than `io.LimitReader`, which ends a body that is too long as if it
// were the whole of it: the store would keep the first 64 MiB of something
// larger as though that were the file.
type limited struct {
	r    io.Reader
	left int64
}

func (l *limited) Read(p []byte) (int, error) {
	if l.left < 0 {
		return 0, ErrTooLarge
	}

	// One byte more than is left, so that a body of exactly the limit ends
	// with the reader's EOF and one byte longer is told apart.
	if int64(len(p)) > l.left+1 {
		p = p[:l.left+1]
	}
	n, err := l.r.Read(p)
	l.left -= int64(n)
	if l.left < 0 {
		return n, ErrTooLarge
	}

	return n, err
}

// Open is the file `digest` of `tenant`, as a handler serves it: its bytes,
// which the caller closes, how many there are, and when the tenant's namespace
// last took it, for `Last-Modified` -- zero when the store does not say.
//
// It reads the tenant's namespace and never the inbox, so what has been
// uploaded and not claimed is NotFound, as is what was never uploaded at all
// and a digest that is not one.
func (s *Store) Open(ctx context.Context, tenant pdid.Id, digest string) (io.ReadSeekCloser, int64, time.Time, error) {
	if tenant.IsZero() {
		return nil, 0, time.Time{}, errNoTenant
	}
	if checkDigest(digest) != "" {
		return nil, 0, time.Time{}, errNotFound
	}

	r, info, err := s.stores.Use(tenantNamespace(tenant)).Open(ctx, flob.Digest(digest))
	if err != nil {
		if errors.Is(err, flob.ErrNotExist) {
			return nil, 0, time.Time{}, errNotFound
		}
		return nil, 0, time.Time{}, failed(ctx, err)
	}

	size, err := info.Size(ctx)
	if err != nil {
		r.Close()
		return nil, 0, time.Time{}, failed(ctx, err)
	}

	// The time is a nicety -- a conditional request on it, which the digest
	// as an ETag answers better -- and a store that cannot say it, or an entry
	// erased since it was opened, is no reason not to serve what is open.
	added, _ := info.Added(ctx)

	return r, size, added, nil
}

// held is the size of the file `digest` of `tenant`, refused in the words
// [Store.Open] refuses in: what a download asks inside the chain, which opens
// nothing it would have to keep open past the call.
func (s *Store) held(ctx context.Context, tenant pdid.Id, digest string) (int64, error) {
	if tenant.IsZero() {
		return 0, errNoTenant
	}
	if checkDigest(digest) != "" {
		return 0, errNotFound
	}

	size, err := sizeIn(ctx, s.stores.Use(tenantNamespace(tenant)), flob.Digest(digest))
	switch {
	case errors.Is(err, flob.ErrNotExist):
		return 0, errNotFound
	case err != nil:
		return 0, failed(ctx, err)
	}

	return size, nil
}

var errNotFound = status.Error(codes.NotFound, "no file of this tenant has this digest")
