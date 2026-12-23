package searchopensearch

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/lesomnus/otx/log"

	"github.com/lesomnus/payday/config"
	"github.com/lesomnus/payday/search"
)

// Name is what a deployment names this engine by, in `search.engine`.
const Name = "opensearch"

func init() {
	config.RegisterSearch(Name, func(ctx context.Context, c config.SearchConfig) (search.Engine, error) {
		var v Config
		if err := c.Decode(&v); err != nil {
			return nil, err
		}
		// The log the server is built under, which `config` hands an
		// adapter to say things in later (see config.RegisterSearch).
		v.Log = log.From(ctx)
		return Open(ctx, v)
	})
}

// DefaultTimeout is how long a call to the cluster may take, every request of
// it, when its context sets no deadline. payday hands each of its calls one --
// the loop's a minute, a search three seconds, [search.Fresh] two -- so this
// bounds what an app calls itself, or a caller that hands none.
//
// It is also the most a deployment may set: payday's contract has every write
// land within a minute of when it began, or not at all, which is what lets the
// second write of a removal, a grace later, come after every put that was on
// its way ([search.Reindexer]). A longer timeout is refused as the process
// starts.
const DefaultTimeout = time.Minute

// Config is what a deployment tells the adapter, as `search.options`:
//
//	search:
//	  engine: opensearch
//	  options:
//	    addrs: [https://search-0:9200, https://search-1:9200]
//	    username: app
//	    password_file: /run/secrets/search
//	    ca_file: /etc/app/search-ca.pem
//	    index: app
//
// The password and the CA are written out, read from the environment through
// `${env:NAME}`, which the configuration resolves before this is told them, or
// named by a file: `password_file` and `ca_file`, which this adapter reads. A
// `${file:/path}` written in `search.options` is refused as the process
// starts: the configuration reads a file only into a field declared for it,
// and the options are a map. The secret is under `password`, the name
// `config.SearchConfig` says an adapter keeps a secret under, so that it is
// printed redacted -- and one read through `${env:}` as the reference; a
// file's path is printed as it is, and so is an address, one with an account
// in it being refused.
type Config struct {
	// Addrs are the cluster's nodes, each as `https://host:9200`. A request
	// that one does not answer goes to the next.
	Addrs []string `yaml:"addrs"`

	// Username and Password sign in with the security plugin's basic
	// authentication. Neither is a cluster without the plugin: a laptop.
	//
	// A password is refused with a node at `http://` that is not on this
	// host's loopback (`localhost`, 127.0.0.0/8, ::1): basic authentication
	// sends it with every request, which over plain HTTP is in the clear.
	Username string `yaml:"username"`
	Password string `yaml:"password"`

	// PasswordFile is the path of a file whose content is the password, for
	// a deployment that keeps its secrets in files -- Docker's, a Kubernetes
	// volume: `${file:}` is not read inside `search.options` (see [Config]).
	// It is read once, as the engine is built ([New]), so a password rotated
	// in its file is read by the next process, as a value read through a
	// reference is. What is read is as the configuration reads a file into a
	// `ref.String`: without one trailing newline, "\n" or "\r\n", which `echo`
	// and editors leave, and nothing else trimmed; a file of nothing, one
	// that is not a regular file, or one over 1 MiB is refused, naming the
	// option and the path and never what the file holds. Not with
	// `password`; a password read from it is held to everything `password`
	// is. Printed as written: it is a path.
	PasswordFile string `yaml:"password_file"`

	// CA is the PEM bundle the nodes' certificates chain to, written out.
	// Empty is the system's.
	CA string `yaml:"ca"`

	// CAFile is the path of a file holding the PEM bundle, read as
	// [Config.PasswordFile] is, once, as the engine is built. Not with `ca`.
	CAFile string `yaml:"ca_file"`

	// Index is what this deployment's index names begin with, and what makes
	// them this deployment's: every index under it is one this deployment may
	// write, swap and remove, and none other is. Required, with no default --
	// two deployments sharing a cluster under one default would remove each
	// other's. Lower-case letters, digits, `-` and `.`, from a letter, and
	// not ending in either: the adapter names `<index>-...`, and a prefix
	// `app-` would name `app--robot`.
	//
	// Two deployments on one cluster take prefixes neither of which is the
	// other's followed by a dash: the adapter of `app` never touches
	// `app-eu`'s indexes, but an account whose role is narrowed to `app-*`
	// may, which is what the role is there to stop. This adapter cannot see
	// another deployment's configuration to refuse it; see the guide.
	Index string `yaml:"index"`

	// Timeout is how long a call may take, every request it makes, when its
	// context sets no deadline; zero is [DefaultTimeout], which is also the
	// most it may be.
	Timeout time.Duration `yaml:"timeout"`

	// EveryWord leaves out, of the unspecified mode, a value found by holding
	// only some of the words of what was typed: it is then found by being
	// the whole of it, holding every word of it, beginning with it, having a
	// word that begins with it, every word with a letter wrong, or holding it
	// anywhere. False unless said.
	//
	// The tier it leaves out is right for a ranked handful a person picks one
	// from, where it comes last, and wrong for an app that puts what is found
	// into a list it filters, orders and counts itself: a candidate carries no
	// tier to leave it out by, and nori makes pieces of one typed word, so
	// without this `E2E-ABC12` -- `e`, `2`, `e`, `abc`, `12` -- finds a row
	// named `웹 서버 2`, `kb-1` the row tagged `KB-2`, and `개발팀` the one
	// named `플랫폼팀`. Such an app says it for every deployment of itself, in
	// code, on the options before it builds the engine; a deployment may say
	// it in `search.options`. It changes what a search asks and nothing of
	// what is indexed: an index made either way answers both.
	EveryWord bool `yaml:"every_word"`

	// ForceRefresh makes [Engine.Write] refresh the shards it wrote to at
	// once (`refresh=true`) and answer when they are, rather than wait for
	// the index's next scheduled refresh (`refresh=wait_for`). False unless
	// said. Either way what a Write wrote is found when it answers
	// ([search.Fresh]); what differs is who pays.
	//
	// Waiting asks nothing more of the cluster and costs the call up to
	// `index.refresh_interval`, one second unless an index says otherwise:
	// on one node, one document written twenty times, one Write after
	// another, was answered in a median of 1.007 s and at most 1.020 s --
	// each began just after the refresh the one before waited for, and
	// waited out the whole of the next. Refreshing at once answered the same
	// in a median of 18 ms and at most 30 ms, and costs the cluster a
	// refresh of the shards written to for every Write, which OpenSearch's
	// documentation of indexing a document says of `refresh=true`: "Use
	// sparingly, as frequent refreshes can significantly impact
	// performance." Unlike [Config.EveryWord], which is how an app searches
	// and so the app's alone, this is how the cluster is loaded, which a
	// deployment knows something of too. So an app whose calls a person
	// waits on -- save, and go on -- sets it in code, on the options before
	// it builds the engine, as EveryWord is set, for a deployment that does
	// not say it; a deployment that writes searched rows many times a second
	// says `false`.
	//
	// It is Write's alone: a fill's puts wait for no refresh
	// (`refresh=false`), and its indexes are refreshed once, before the
	// swap; a tenant's removal refreshes its indexes and its deletes as it
	// did. It changes nothing of what is indexed, and `index.json` and
	// [mappingVersion] do not move for it.
	ForceRefresh bool `yaml:"force_refresh"`

	// Wrap, when set, wraps the HTTP transport every request goes through:
	// a test's way to see what the cluster was asked. Not configuration.
	Wrap func(http.RoundTripper) http.RoundTripper `yaml:"-"`

	// Log is what the adapter says the little it says in: that it left
	// something behind it meant to remove. Never a query, nor anything the
	// cluster answered of one. Nil is slog's default; the engine a
	// deployment names is handed the server's. Not configuration.
	Log *slog.Logger `yaml:"-"`
}

// prefixName is what an index name may begin with: lower case, from a letter,
// and nothing OpenSearch would read as a pattern, a date math expression or a
// name of its own (`_`, `+`, `-` first).
var prefixName = regexp.MustCompile(`^[a-z][a-z0-9.-]*$`)

// Engine is a deployment's search engine on an OpenSearch cluster: a
// [search.Engine] and every ability `search` asks for beside it --
// [search.Reindexer], [search.Counter], [search.IndexRemover] and
// [search.TenantRemover]. See the package comment for what it keeps and how.
//
// It is safe for use from many goroutines, and in many processes at once
// against one cluster: it keeps nothing of the cluster's between calls.
type Engine struct {
	c      *client
	prefix string
	log    *slog.Logger

	// everyWord is [Config.EveryWord], this engine's and no other's: two
	// engines in one process may each say it differently.
	everyWord bool

	// refresh is what [Engine.Write]'s bulk says of a refresh:
	// `wait_for`, or `true` with [Config.ForceRefresh].
	refresh string

	// window is the most hits one search asks for: [resultWindow] but in a
	// test, which makes it shorter with the index's own setting below.
	window int

	// settings is laid over what each index is made with: a test's way to
	// make a window shorter than OpenSearch's default. Nil in a deployment.
	settings map[string]any
}

// New is the engine `c` describes. It asks the cluster nothing; [Open] is New
// and one request that the cluster answers and signs this account in.
func New(c Config) (*Engine, error) {
	if c.Index == "" {
		return nil, errors.New("index: names no prefix; say what this deployment's index names begin with, such as `app`")
	}
	if c.Timeout < 0 {
		return nil, fmt.Errorf("timeout: %s is less than nothing; say zero, which is the default and the most there is, %s, or less than that", c.Timeout, DefaultTimeout)
	}
	if c.Timeout > DefaultTimeout {
		return nil, fmt.Errorf("timeout: %s is longer than the minute a write must land within (search.Reindexer); say %s or less", c.Timeout, DefaultTimeout)
	}
	if !prefixName.MatchString(c.Index) || len(c.Index) > 100 || strings.HasSuffix(c.Index, "-") || strings.HasSuffix(c.Index, ".") {
		return nil, fmt.Errorf("index: %q is not the start of an index name: lower-case letters, digits, `-` and `.`, from a letter and not ending in `-` or `.`", c.Index)
	}
	c, err := c.readFiles()
	if err != nil {
		return nil, err
	}
	cl, err := newClient(c)
	if err != nil {
		return nil, err
	}
	l := c.Log
	if l == nil {
		l = slog.Default()
	}
	refresh := "wait_for"
	if c.ForceRefresh {
		refresh = "true"
	}
	return &Engine{c: cl, prefix: c.Index, log: l, everyWord: c.EveryWord, refresh: refresh, window: resultWindow}, nil
}

// Open is [New], and the first contact: the cluster is asked who this account
// is, so that an address, a password or a CA that is wrong stops the process
// as it starts rather than at its first search. What could not be reached is
// tried again by `config` for a while; what was refused is not.
func Open(ctx context.Context, c Config) (*Engine, error) {
	e, err := New(c)
	if err != nil {
		return nil, err
	}
	if err := e.Ping(ctx); err != nil {
		e.Close()
		return nil, err
	}
	return e, nil
}

// Ping asks the cluster for this deployment's indexes, which is what every
// write begins with: an answer says the cluster is there and lets this
// account read its own, whether it has made any or not.
func (e *Engine) Ping(ctx context.Context) error {
	ctx, cancel := e.c.bound(ctx)
	defer cancel()
	_, err := e.list(ctx)
	return err
}

// Close lets go of the connections the engine keeps.
func (e *Engine) Close() { e.c.close() }

// mappingVersion is the version of what this adapter makes an index with --
// the analyzers, the fields, how a document is written into them -- recorded
// on each generation's marker. An index made by a build with another one holds
// documents this build would not find the same way, so [Engine.IndexState]
// answers a shape that is not payday's for it, and the loop makes the index
// again as it would for a schema that changed. Move it with any change to
// `index.json` or to what [doc] writes -- and not with one to what a search
// asks alone, such as [Config.EveryWord], which an index made before answers.
const mappingVersion = 2

//go:embed index.json
var indexJSON []byte

// body is what an index is made with: `index.json`, and on a marker, what the
// generation was made for.
func (e *Engine) body(shape string, marker bool, aliases []string) (map[string]any, error) {
	var v map[string]any
	if err := json.Unmarshal(indexJSON, &v); err != nil {
		return nil, err
	}
	if marker {
		v["mappings"].(map[string]any)["_meta"] = map[string]any{
			"payday": map[string]any{"shape": shape, "mapping": mappingVersion},
		}
	}
	if len(e.settings) > 0 {
		ix := v["settings"].(map[string]any)["index"].(map[string]any)
		for k, x := range e.settings {
			ix[k] = x
		}
	}
	if len(aliases) > 0 {
		as := map[string]any{}
		for _, a := range aliases {
			as[a] = map[string]any{}
		}
		v["aliases"] = as
	}
	return v, nil
}

// create makes an index, and answers once its shard can take a write.
// Whether it was made here or already was is `made`.
//
// A new index answers a write or a search with 503 until its primary shard is
// allocated; the cluster is asked to wait for that before it answers, and when
// its answer says it stopped waiting first, the index is asked until it
// answers -- for as long as `ctx` allows.
func (e *Engine) create(ctx context.Context, name string, body map[string]any) (made bool, err error) {
	var v struct {
		Shards bool `json:"shards_acknowledged"`
	}
	err = e.c.call(ctx, "PUT", "/"+url.PathEscape(name)+"?wait_for_active_shards=1", body, &v)
	switch {
	case isType(err, "resource_already_exists_exception"):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("make %s: %w", name, err)
	case v.Shards:
		return true, nil
	}
	for {
		err := e.c.call(ctx, "GET", "/"+url.PathEscape(name)+"/_count", nil, nil)
		if err == nil {
			return true, nil
		}
		if !isStatus(err, 503) {
			return true, fmt.Errorf("wait for %s: %w", name, err)
		}
		t := time.NewTimer(200 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return true, fmt.Errorf("wait for %s: %w", name, ctx.Err())
		case <-t.C:
		}
	}
}

// version is a [search.Doc]'s version as OpenSearch keeps one: a non-negative
// long, compared as a number. Microseconds since the start of year one, so
// that order is kept for every time a version can be -- the zero time, which
// payday never writes but a caller may, is 0, and a long holds microseconds
// for some 292,000 years past it. A time is cut to the microsecond, as every
// time payday stamps already is; two that differ by less are one version, of
// which the later write is kept.
func version(t time.Time) (int64, error) {
	if t.Before(time.Time{}) {
		return 0, fmt.Errorf("a version before the year one, %s, which no row is stamped with", t)
	}
	return t.UnixMicro() - year1, nil
}

// year1 is the start of year one in microseconds since 1970.
var year1 = time.Time{}.UnixMicro()

var (
	_ search.Engine        = (*Engine)(nil)
	_ search.Reindexer     = (*Engine)(nil)
	_ search.Counter       = (*Engine)(nil)
	_ search.IndexRemover  = (*Engine)(nil)
	_ search.TenantRemover = (*Engine)(nil)
)
