// Package asset keeps the files rows refer to: the bytes in a flob store, and
// on the row a [pdpb.Asset] naming them by digest.
//
// # The flow
//
// A client uploads a file over HTTP and has its digest. It then writes a row
// whose request carries that digest, and whoever handles the write hands the
// request's asset to [Store.Claim], with the tenant the row belongs to; what
// Claim answers is what the row keeps. The file is downloaded by the URL that
// answer carries ([Store.Open]), or, where the store can sign one, from the
// store itself by a URL it signed for a short while.
//
// The upload is in one of two ways, and a client asks which first ([Handler]):
// with the digest and the size, which it computed, the handler answers that
// the tenant's namespace holds the file already, or with a URL the store
// signed for the bytes to be sent straight to it for that tenant (a bucket:
// [flob.NamespaceUploader]), or, on a store that cannot sign, with its own
// upload path, where the bytes are sent to the server and the server computes
// the digest ([Store.Upload]). A store that can sign and does not is a
// refusal, unless the deployment says it is not
// ([Options.UploadThroughServer]). A
// file sent straight to a bucket is kept under the tenant the URL was signed
// for and is in no namespace until a claim of that tenant takes it in, and so
// is downloaded once a row refers to it.
//
// The bytes never travel through an RPC. A message is held whole in memory,
// capped at the server's message size and a third larger again as a browser's
// JSON, and a client that has to send a file in one is a client that has been
// given the wrong door. `embedded` is the exception, for a file small enough
// that a second request costs more than the bytes do, and its limit is what
// keeps it from becoming the door again.
//
// # A file is reached by its tenant and its digest
//
// A file is in a tenant's namespace because bytes were sent for that tenant:
// uploaded to a path that names it ([Store.Upload]), uploaded straight to a
// bucket by a URL signed for it and taken in by a claim of its row
// ([Store.Claim]), written inside a call that writes one of its rows
// (`embedded`), or copied there by the app's own code ([Store.Copy]). Nothing
// else puts one there. A download, a claim and an ask each look in the
// namespace of the tenant they are for, and a claim at that tenant's own
// upload too, and nowhere else.
//
// So reaching a file takes naming a tenant whose namespace holds it, and its
// digest. The digest alone is nothing: that another tenant holds the same
// bytes -- or that the store's pool does, where flob keeps them once for every
// namespace -- is not something a claim, an ask or a download for this tenant
// finds, and each answers a digest another tenant holds as it answers one
// nobody holds, by the same requests to the store. That is the whole of what
// this package decides.
//
// Who may name which tenant is the handler's to ask and the app's to change.
// The handler admits a call by the app's chain, and then only to the caller's
// own tenant ([OwnTenant]). An app whose callers reach another's files says so
// in one option, [WithTenantRule], with a rule of this package's -- the tenants
// the wall lets the call see ([InScope]), any ([AnyTenant]), the app's own
// question ([TenantsBy]), one for uploads and another for downloads
// ([ByMethod]) -- or of its own; a tenant a rule refuses is answered as one
// that is not there ([ErrTenantRefused]). And a row's tenant is what the
// layers in front say it is: a claim is asked for the row's tenant, not the
// caller's, and no rule is asked of it, nor of [Store.Copy], which only the
// app's own code calls. A digest is SHA-256 and is not guessed,
// but it is not a secret either -- it is on every row that refers to the file
// -- and so it is not what admits anybody to anything.
//
// # A namespace a tenant
//
// The files are kept in flob namespaces, and the one a row's files are in is
// named after the row's tenant ([NamespaceOf]): the same name is the segment
// of the URL before the digest. It is also what a [flob.Stores] tells its
// stores apart by: an app that keeps some tenants' files in another bucket
// hands in stores whose `Use` routes by the name, and nothing here changes for
// it.
//
// An upload lands in the namespace its URL names, or the caller's own tenant's
// for none, and a claim finds the file in the namespace of the row's tenant.
// A file uploaded for one tenant and written on a row of another is not
// found: the client uploads for the row's tenant, or the app, having decided
// the caller may, copies it there with [Store.Copy]. flob's [flob.PoolLinker],
// which would take a blob from the pool into a namespace by its digest alone,
// is not used, nor [flob.UploadPresigner], whose uploads land in the pool and
// only that would take into a namespace.
//
// # A file nothing refers to
//
// Is kept. A file uploaded and never written on a row, and one a row let go of
// -- the row erased, its field changed or cleared -- stays where it is. Which
// files no row refers to is not a question this package asks, and the store's
// own tools do not answer it either: [flob.Reclaimer], which the operator
// runs, takes only bytes no namespace holds any more -- an upload straight to
// a bucket that no row claimed, once it is older than the reclaim's grace,
// and what an erasure left -- and a bucket's lifecycle rules know nothing of
// rows. A file in a namespace, uploaded through the server, claimed or let go
// of by its row, stays there until it is erased.
//
// An app that has to be rid of files now -- a person forgotten -- erases them
// ([Store.Erase], through the generated `pd.AssetErase`, which asks the rows
// first), or empties a tenant's namespace as the tenant leaves
// ([Store.Empty]).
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
// the bytes moved once they have -- or, on a store that signs URLs, moved
// between the client and the store, by a URL the handler answers with: for an
// upload, one signed for the namespace the path names. It is
// the one part of this package that knows who is calling, and it asks only
// which tenant is the caller's own, for a path that names it as `_` or names
// none -- and whether the caller may name the tenant the path does
// ([TenantRule]).
//
// # What it does not know
//
// Configuration, and anything of who is calling outside its handler. The
// tenant is an argument to the store because which tenant a row is of is a
// question for the layers in front; the store knows where the bytes are.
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
	DefaultPath = "/files/"

	// DefaultUploadLimit is the most one upload may be, in bytes: 64 MiB.
	DefaultUploadLimit int64 = 64 << 20

	// DefaultEmbeddedLimit is the most `embedded` may be, in bytes: 64 KiB.
	// Small on purpose: see the package comment.
	DefaultEmbeddedLimit int64 = 64 << 10

	// DefaultRedirectTTL is how long a URL a store signed for a download is
	// good for: five minutes. Short on purpose: whoever holds the URL until
	// then downloads the file, and nothing takes it back. It need only
	// outlast the redirect it is answered in.
	DefaultRedirectTTL = 5 * time.Minute

	// DefaultUploadTTL is how long a URL a store signed for an upload is good
	// for: five minutes. Short for the reason [DefaultRedirectTTL] is; the
	// client asks for it with the digest in hand and sends the bytes at once,
	// and an upload that began before the end is not cut off by it.
	DefaultUploadTTL = 5 * time.Minute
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

	// RedirectTTL is how long a URL the store signs for a download is good
	// for, on a store that signs them ([flob.Presigner]); see [Handler].
	RedirectTTL time.Duration

	// UploadTTL is how long a URL the store signs for an upload is good for,
	// on a store that signs them for a namespace ([flob.NamespaceUploader]);
	// see [Handler].
	UploadTTL time.Duration

	// UploadThroughServer has an upload go through this server where the
	// store can sign one and does not. False refuses it, and refuses to
	// start on a store that will not ([Store.Check]).
	UploadThroughServer bool
}

// Store is where the files of every tenant are kept, on a [flob.Stores].
//
// It is safe for concurrent use, as far as the flob stores it is built on are.
type Store struct {
	stores   flob.Stores
	path     string
	upload   int64
	embedded int64
	redirect time.Duration
	signUp   time.Duration
	through  bool

	unsigned unsigned
}

// New answers with a Store on `stores`.
func New(stores flob.Stores, o Options) (*Store, error) {
	if stores == nil {
		return nil, errors.New("asset: no flob stores to keep the files in")
	}

	s := &Store{
		stores:   stores,
		path:     o.Path,
		upload:   o.UploadLimit,
		embedded: o.EmbeddedLimit,
		redirect: o.RedirectTTL,
		signUp:   o.UploadTTL,
		through:  o.UploadThroughServer,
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
	if s.redirect <= 0 {
		s.redirect = DefaultRedirectTTL
	}
	if s.signUp <= 0 {
		s.signUp = DefaultUploadTTL
	}

	if !strings.HasPrefix(s.path, "/") || !strings.HasSuffix(s.path, "/") {
		return nil, fmt.Errorf("asset: path %q: it begins and ends with a `/`, so that a URL is the path, the namespace and the digest", s.path)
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
// kept in has been made, and is of the layout this build knows -- and, of a
// store that can take an upload straight from a client, whether it does. A
// process asks it as it starts, whether or not it made anything itself, and
// refuses to serve rather than fail at the first upload. It makes no table and
// takes no lock; a bucket is asked with a write of one small object
// (`probe/checksum`, flob's). A store with neither question -- a directory,
// memory -- answers nil, and so does a nil store, an app's that keeps no
// files: the check sits in a chain of the app's own, where an `if` around it
// would be the one link that reads differently.
//
// A bucket that will not sign an upload is refused with what it said, or, with
// [Options.UploadThroughServer], logged. One that gave no answer is logged and
// is no refusal: an ask is Unavailable until it answers. Only stores that say
// they can be asked are ([flob.PresignChecker]); of others, an app's that
// route by namespace without an `Unwrap` among them, an ask is what finds out.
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
		return s.checkDirect(ctx)
	}

	err := v.Check(ctx)
	switch {
	case err == nil:
		return s.checkDirect(ctx)
	case errors.Is(err, flob.ErrSqlNotInitialized):
		return fmt.Errorf("assets: the files' tables are not this build's (%w); a migration of the app's makes them: `init` on a new store, `serve` with `db.migrate: true`, or the app's own command that migrates (`migrate`, where `pd new` wrote it)", err)
	default:
		return fmt.Errorf("assets: %w", err)
	}
}

// namespacePrefix is what the name of a tenant's namespace starts with; see
// [NamespaceOf].
//
// A prefix and the tenant's identifier, rather than the identifier alone as
// the trail's archive names its namespaces: on a flob store that is also the
// archive, a bare identifier would make the tenant's audit chunks files to
// download by digest.
const namespacePrefix = "asset-"

// NamespaceOf is the name of the flob namespace the files of `tenant`'s rows
// are kept in: `asset-` and the identifier as payday writes one. It is what
// the [flob.Stores] a Store is made on is asked to `Use`, so stores that keep
// some tenants' files elsewhere -- another bucket -- route by it.
func NamespaceOf(tenant pdid.Id) string { return namespacePrefix + tenant.String() }

// URL is where the file `digest` of `tenant` is downloaded from: the path,
// the tenant and the digest. Relative to the server's HTTP address, which the
// server does not know -- a client resolves it against the address it reached
// the server by.
func (s *Store) URL(tenant pdid.Id, digest string) string {
	return s.path + tenant.String() + "/" + digest
}

// Upload stores what `r` reads in the namespace of `tenant`, and answers
// with its digest and size, and whether it is new. Not with a URL: a file is
// downloaded by the one a row that refers to it holds, which [Store.Claim]
// writes.
//
// More than [Store.UploadLimit] is [ErrTooLarge], and nothing of it is kept.
// Bytes the namespace already holds are the same answer, not new.
func (s *Store) Upload(ctx context.Context, tenant pdid.Id, r io.Reader) (*pdpb.Asset, bool, error) {
	if tenant.IsZero() {
		return nil, false, errNoTenant
	}

	held := s.stores.Use(NamespaceOf(tenant))
	m, err := held.Add(ctx, flob.Meta{}, &limited{r: r, left: s.upload})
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
	default:
		return nil, false, failed(ctx, err)
	}

	size, err := sizeIn(ctx, held, m.Digest)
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
// What the namespace does not hold is NotFound, as is a digest that is not
// one.
func (s *Store) Open(ctx context.Context, tenant pdid.Id, digest string) (io.ReadSeekCloser, int64, time.Time, error) {
	if tenant.IsZero() {
		return nil, 0, time.Time{}, errNoTenant
	}
	if checkDigest(digest) != "" {
		return nil, 0, time.Time{}, errNotFound
	}

	r, info, err := s.stores.Use(NamespaceOf(tenant)).Open(ctx, flob.Digest(digest))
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

	size, err := sizeIn(ctx, s.stores.Use(NamespaceOf(tenant)), flob.Digest(digest))
	switch {
	case errors.Is(err, flob.ErrNotExist):
		return 0, errNotFound
	case err != nil:
		return 0, failed(ctx, err)
	}

	return size, nil
}

// presign is a URL the namespace of `tenant` signed for downloading `digest`
// straight from where it keeps it, and when it stops being good: after
// [Options.RedirectTTL]. [errNoPresign] from a store that signs none. Any
// other error is the store's, and the caller serves the bytes instead.
func (s *Store) presign(ctx context.Context, tenant pdid.Id, digest string) (string, time.Time, error) {
	p, ok := flob.AsPresigner(s.stores.Use(NamespaceOf(tenant)))
	if !ok {
		return "", time.Time{}, errNoPresign
	}

	// Read before signing, so that the time said is never later than the
	// signature's own.
	expires := time.Now().Add(s.redirect)
	u, _, err := p.PresignOpen(ctx, flob.Digest(digest), s.redirect)
	if err != nil {
		return "", time.Time{}, err
	}
	if u == "" {
		return "", time.Time{}, errors.New("the store signed an empty URL")
	}

	return u, expires, nil
}

var errNoPresign = errors.New("the store signs no URL to download from")

var errNotFound = status.Error(codes.NotFound, "no file of this tenant has this digest")
