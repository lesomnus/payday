package pdcmd

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/flg"

	"github.com/lesomnus/payday/asset/assetclient"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
)

// Files is how a file named on the command line reaches the server: where a
// `payday.Asset` is expected, `"@path"` is that file.
//
//	app robot patch @acme/arm-01 '{"manual": "@./manual.pdf"}'
//
// With a client, the file is uploaded before the call and written as the
// `ref` the upload answered; with none -- no [Options.Files], or one that
// answers nil -- its bytes are written inside the call, `embedded`, which a
// server takes only of a small file (64 KiB unless it says otherwise). Either
// way `name` is the file's base name and `media_type` is what its extension
// says, and nothing when the extension says nothing.
//
// # Asked when a command runs
//
// For the reason a [Connector] is: the server's HTTP address is in the
// configuration, which has not been read when the tree is built. So the
// client is asked for when a command has a file to send and not before -- a
// command that names none never asks -- and an app whose configuration names
// no HTTP address answers nil, and its files go inside the call.
//
// The HTTP address and not the gRPC one the connection dials: the files are
// served by the server's second listener, `server.http`. And the credential
// is the one the commands' calls carry, put on the client with
// [assetclient.WithAuth].
//
// A file goes to the namespace of the caller's own tenant, and a row takes
// only a file its own tenant's namespace holds: one uploaded for another
// tenant is refused, as though nothing had been uploaded, on every store. A
// caller who writes a row of a tenant other than their own, or who is of no
// tenant, names the row's with `--files-for`, and the refusal of a write
// without it says so.
//
// `--in protojson` reads no `"@path"`, as it reads no reference: it is
// protojson exactly, and a string is not a `payday.Asset` there.
type Files interface {
	// Files answers with the client to upload with, or nil for none.
	Files(ctx context.Context) (*assetclient.Client, error)
}

// StaticFiles is the [Files] of a client already made: a test's, or an
// embedded deployment's.
func StaticFiles(c *assetclient.Client) Files { return staticFiles{c} }

type staticFiles struct{ c *assetclient.Client }

func (s staticFiles) Files(context.Context) (*assetclient.Client, error) { return s.c, nil }

// assetName is the message a `"@path"` stands in for.
const assetName = "payday.Asset"

// named is the files a request names, opened as the request is read and sent
// once all of it has been: a file that cannot be read is an error before
// anything is uploaded or called.
type named struct {
	files Files

	// tenant is what --files-for said, and the zero identifier -- the
	// caller's own -- where it said nothing.
	tenant pdid.Id

	slots []*slot

	// embedded is what was written inside the call, and uploaded what went
	// to a namespace before it, for [named.explain].
	embedded []string
	uploaded []string
}

// filesForOf is the tenant --files-for names, and the zero identifier for a
// command without the flag or a flag that said nothing.
func filesForOf(cmd *xli.Command) (pdid.Id, error) {
	v, ok := flg.Find[string](cmd, "files-for")
	if !ok || v == "" {
		return pdid.Nil, nil
	}
	id, err := pdid.Parse(v)
	if err != nil {
		return pdid.Nil, fmt.Errorf("--files-for %s: not a tenant's identifier: %w", v, err)
	}
	// Refused here, since the server would not: it holds the identifier in a
	// path to no tenant, and a holder's would put the file in a namespace no
	// row is of -- never what the flag was meant to say.
	if d, ok := pdid.TenantDomain(); ok && id.Domain() != d {
		return pdid.Nil, fmt.Errorf("--files-for %s: %w", v, &pdid.DomainError{Want: d, Got: id.Domain()})
	}

	return id, nil
}

// slot is one `"@path"`, and the object standing in its place in the
// request's JSON, filled once the file has been sent.
type slot struct {
	path string
	f    *os.File
	into map[string]any
}

// add opens the file `text` names, and answers with what stands in its place
// until [named.send] fills it.
func (n *named) add(text string) (any, error) {
	p := strings.TrimPrefix(text, "@")
	if p == "" {
		return nil, fmt.Errorf("%q names no file: a file is \"@\" and its path", text)
	}

	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && info.IsDir() {
		err = fmt.Errorf("%s is a directory, and a file is what is written here", p)
	}
	if err != nil {
		f.Close()
		return nil, err
	}

	s := &slot{path: p, f: f, into: map[string]any{}}
	n.slots = append(n.slots, s)

	return s.into, nil
}

// send uploads each file, or embeds it when there is no client, and fills its
// place in the request.
func (n *named) send(ctx context.Context) error {
	if n == nil || len(n.slots) == 0 {
		return nil
	}

	var c *assetclient.Client
	if n.files != nil {
		var err error
		if c, err = n.files.Files(ctx); err != nil {
			return err
		}
	}

	for _, s := range n.slots {
		name := filepath.Base(s.path)
		typ := mediaTypeOf(name)

		if c == nil {
			// Read whole, and refused by the server if it is more than it
			// takes in a call: what the limit is, is the server's to say.
			b, err := io.ReadAll(s.f)
			if err != nil {
				return fmt.Errorf("%s: %w", s.path, err)
			}
			s.into["embedded"] = base64.StdEncoding.EncodeToString(b)
			n.embedded = append(n.embedded, s.path)
		} else {
			opts := []assetclient.UploadOption{assetclient.Name(name), assetclient.MediaType(typ)}
			if !n.tenant.IsZero() {
				opts = append(opts, assetclient.Tenant(n.tenant))
			}
			a, err := c.Upload(ctx, s.f, opts...)
			if err != nil {
				return n.unsent(s.path, err)
			}
			n.uploaded = append(n.uploaded, s.path)
			b, err := protojson.Marshal(a.GetRef())
			if err != nil {
				return err
			}
			ref, err := decodeJSON(b)
			if err != nil {
				return err
			}
			s.into["ref"] = ref
		}

		s.into["name"] = name
		if typ != "" {
			s.into["mediaType"] = typ
		}
	}

	return nil
}

func (n *named) close() {
	if n == nil {
		return
	}
	for _, s := range n.slots {
		s.f.Close()
	}
}

// unsent is `err`, the refusal of the upload of `path`, with --files-for named
// where the tenant is what it is about: a caller of no tenant who named none,
// and one the server refuses the tenant it named, which it answers as a tenant
// that is not there.
func (n *named) unsent(path string, err error) error {
	err = fmt.Errorf("upload %s: %w", path, err)
	if n.tenant.IsZero() && pderr.ReasonOf(err) == pderr.NoTenant {
		return fmt.Errorf("%w\nthis caller is of no tenant of its own: say the tenant of the row the file is for with --files-for <tenant>", err)
	}
	if !n.tenant.IsZero() && status.Code(err) == codes.NotFound {
		return fmt.Errorf("%w\nthe server takes no file from this caller for tenant %s (--files-for): it takes them for the caller's own tenant, and for another only where the app says so (asset.WithTenantRule)", err, n.tenant)
	}

	return err
}

// explain is `err`, a refusal of a call that carried files, with what to do
// about it.
func (n *named) explain(err error) error {
	if err == nil || n == nil {
		return err
	}
	if len(n.uploaded) > 0 {
		return n.misplaced(err)
	}
	if len(n.embedded) == 0 {
		return err
	}

	// A file larger than the server takes in a call is refused at its
	// `embedded`, or by gRPC as a message too large, and neither says that the
	// command could have uploaded it. gRPC's refusal has no reason, being made
	// before anything of payday's runs; a rate limit's has one, and is not this.
	reason := pderr.ReasonOf(err)
	refused := status.Code(err) == codes.ResourceExhausted && (reason == "" || reason == pderr.TooLarge)
	for _, v := range pderr.Violations(err) {
		if v.Field == "embedded" || strings.HasSuffix(v.Field, ".embedded") {
			refused = true
		}
	}
	if !refused {
		return err
	}

	return fmt.Errorf("%w\n%s was sent inside the call, since this command has no address to upload files to, and the server takes only a small file that way: configure the command with the server's HTTP address (`server.http`) to upload it (an app hands one to pdcmd as Options.Files)", err, strings.Join(n.embedded, ", "))
}

// mediaTypeOf is the type a file name's extension says, without its
// parameters -- `text/plain` and not `text/plain; charset=utf-8`, which is
// the table's guess at an encoding nobody here read -- and nothing for an
// extension the table does not know.
func mediaTypeOf(name string) string {
	t := mime.TypeByExtension(filepath.Ext(name))
	if t == "" {
		return ""
	}
	v, _, err := mime.ParseMediaType(t)
	if err != nil {
		return ""
	}

	return v
}

// misplaced is `err`, a refusal of a call whose files were uploaded before it,
// with --files-for named where the row could not take them: a `ref.digest`
// refused is a file the row's tenant's namespace does not hold -- uploaded,
// but for another tenant, which a row never takes from -- and the one way the
// command line puts it in the row's is the tenant it uploads for.
func (n *named) misplaced(err error) error {
	if status.Code(err) != codes.FailedPrecondition {
		return err
	}
	found := false
	for _, v := range pderr.Violations(err) {
		if v.Field == "ref.digest" || strings.HasSuffix(v.Field, ".ref.digest") {
			found = true
		}
	}
	if !found {
		return err
	}

	files := strings.Join(n.uploaded, ", ")
	if n.tenant.IsZero() {
		return fmt.Errorf("%w\n%s was uploaded for the caller's own tenant, and a row takes only a file uploaded for its own: for a row of another tenant, say that tenant with --files-for <tenant>", err, files)
	}

	return fmt.Errorf("%w\n%s was uploaded for tenant %s (--files-for), and a row takes only a file uploaded for its own: is the row of that one?", err, files, n.tenant)
}
