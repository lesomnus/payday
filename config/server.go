package config

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"

	"github.com/lesomnus/payday/gate"
	"github.com/lesomnus/payday/grpcx"
	"github.com/lesomnus/payday/resource"
)

// DefaultAddr is where a server that was not told where to listen listens.
//
// It is a default and not a fallback the app writes in, because the alternative
// to having one is worse than having the wrong one: an empty address is a
// listener on a port the kernel picked, which serves, answers health checks,
// and is reachable by nobody.
const DefaultAddr = ":50051"

type ServerConfig struct {
	// Addr is the address the gRPC server listens on, e.g. ":50051". Nothing
	// written down is [DefaultAddr]; see [ServerConfig.ListenAddr].
	Addr string `yaml:"addr"`

	Tls TlsConfig `yaml:"tls"`

	// MaxRecvMsgSize is the largest message the server accepts, in bytes.
	// Zero leaves gRPC's own limit, which is 4 MiB.
	//
	// The browser listener holds a call to it too (`web.New`), and as the
	// message arrives: it reads no more of a call's message than this, in
	// every protocol it answers, and a JSON body is measured as the bytes it
	// arrives as rather than as the protobuf it spells.
	MaxRecvMsgSize int `yaml:"max_recv_msg_size"`
	// MaxSendMsgSize is the largest message the server sends, in bytes. Zero
	// leaves gRPC's own limit, which is no limit at all.
	MaxSendMsgSize int `yaml:"max_send_msg_size"`

	// MaxConcurrentStreams is how many calls one connection may have in flight
	// at a time. Zero leaves gRPC's own limit.
	MaxConcurrentStreams uint32 `yaml:"max_concurrent_streams"`

	// Timeout is how long a call that arrived without a deadline of its own is
	// given. A call that named one is left alone, however far away it is.
	//
	// Zero is [grpcx.DefaultTimeout], and a **negative** one caps nothing at
	// all. That is the odd case and it reads oddly on purpose: a server that
	// lets a call run forever is a thing to mean rather than to end up with,
	// and this way the ordinary meaning of an unwritten field is the ordinary
	// answer.
	Timeout time.Duration `yaml:"timeout"`

	// AllowReflection serves gRPC's reflection service, which is what lets
	// grpcurl and the like ask the server what it offers without holding the
	// protobuf definitions.
	//
	// It **shows the schema to anybody who can reach a listener**: every
	// service, message and field, to a caller with no credential, since
	// `auth.PublicDefault` answers reflection to anyone. No row is in it. It
	// is off unless it is turned on.
	//
	// The app is what registers it, in the `Server.Grpc` that `pd new` writes,
	// because a service is registered on a server and nothing here is handed
	// one. An app that does not has a key that does nothing, which `pd doctor`
	// says of one whose configuration file turns it on.
	AllowReflection bool `yaml:"allow_reflection"`

	// AllowGeneralWrites serves the generated `Patch` and `Apply`, the two RPCs
	// an entity's schema may ask for that can write anything it holds. It is
	// **off** unless it is turned on, and turning it on is a decision about the
	// API rather than about a deployment: what a caller may change, and under
	// what conditions, is not something a general write can be told.
	//
	// It closes them at the transport and not in the server stack, so an RPC
	// written by hand goes on being implemented with them. That is what they
	// are for. And it is about those two alone: which methods they are is the
	// app's generated `pd.GeneralWrite` ([ServerConfig.Closed]), so an RPC of
	// the app's own called Patch or Apply is served either way.
	AllowGeneralWrites bool `yaml:"allow_general_writes"`

	Limit LimitConfig `yaml:"limit"`

	Http HttpConfig `yaml:"http"`

	Keepalive KeepaliveConfig `yaml:"keepalive"`
}

// HttpConfig is the second listener: what an app serves to something that
// cannot speak gRPC.
//
// It is a listener of its own and not the same port, because gRPC served
// through `net/http` gives up the transport gRPC brings. Nothing is served at
// all unless an address is written down.
type HttpConfig struct {
	// Addr is the address to listen on, e.g. ":8080". Nothing written down is
	// no second listener.
	//
	// There is no default here, which is the difference between this and
	// [ServerConfig.Addr]: not serving is a perfectly good thing for this one
	// to do, so an unwritten field has an answer already.
	//
	// An address with neither of the switches below turned on is **not** an
	// error, and that is a deliberate reversal: this listener is also where an
	// app puts whatever it serves over HTTP -- a login endpoint, an OIDC
	// callback -- and payday has no way to know it has routes. A deployment
	// that serves those and no browser RPCs is a real one. What that costs is
	// that an address with genuinely nothing behind it answers 404 instead of
	// being refused at startup.
	Addr string `yaml:"addr"`

	// AllowWeb translates the protocols a browser can speak -- Connect and
	// gRPC-Web -- into the gRPC server, so a page reaches the same handlers,
	// the same interceptors and the same wall as anything else. See `web`.
	//
	// It is what a UI needs and it is not only for one: a Connect call is a
	// POST with a JSON body, so it is also the endpoint anything that has an
	// HTTP client and no protobuf can reach.
	AllowWeb bool `yaml:"allow_web"`

	// Origins are the origins a browser may call from. Nothing written down is
	// none, which is not "nothing works": a page served from this same origin
	// makes no cross-origin request and needs no answer from here. What it
	// means is that a UI somewhere else -- which is every `npm run dev` -- has
	// to be named.
	//
	// Each is written as a browser sends it, `http://localhost:5173`, and is
	// compared whole. `*` is refused, and so is whatever no browser sends: a
	// page on an origin named here may call with the cookie its visitor's
	// browser sends, and may sign that visitor in, so there is no way to say all
	// of them. See [ServerConfig.Validate].
	//
	// It is not the wall and it is not authentication. It says which page may
	// make the call; who is calling and what they may see is decided where it
	// is decided for everything else.
	Origins []string `yaml:"origins"`

	// AllowPprof serves the profiles under `/debug/pprof/`. It should stay off
	// anywhere a stranger can reach: it is the heap, the goroutines, and the
	// ability to make the process spend thirty seconds profiling itself.
	AllowPprof bool `yaml:"allow_pprof"`
}

// Serves reports whether there is a second listener at all.
func (c HttpConfig) Serves() bool {
	return c.Addr != ""
}

// Origin reports whether a browser at this origin may make a grpc-web call,
// and is nothing when no origin was named. A `*` is an origin no browser is at,
// also in a configuration nothing validated.
func (c HttpConfig) Origin() func(origin string) bool {
	if len(c.Origins) == 0 {
		return nil
	}

	return func(v string) bool { return slices.Contains(c.Origins, v) }
}

// LimitConfig is how often one caller may call. What "one caller" is, is said
// where callers are worked out and not here; see `gate.ByTenant`.
//
// It is **off** unless a rate is written down, and that is a decision rather
// than an oversight. A deadline can be defaulted because the default only
// touches a call that named none, and a wrong one costs a call. A rate cannot:
// a number picked by a framework is a number nobody measured, and the traffic
// it would refuse is real traffic, on the day the app is busiest. So the
// deployment chooses it and nothing chooses it for them.
type LimitConfig struct {
	// Rate is how many calls a second one caller may make, kept up. Zero --
	// which is what an absent block says -- is no limit at all.
	//
	// A stream is one call, counted when it opens and not for the messages on
	// it nor for how long it stays, against the same count as the rest.
	Rate float64 `yaml:"rate"`

	// Burst is how many may arrive at once before the rate is what is left.
	// Unset is one second's worth, rounded up, and never less than one: a
	// burst below one is a limiter that refuses everything. It is refused
	// with no rate, which it limits nothing without.
	//
	// It is the number that decides whether an honest client is refused. A
	// client that sends its work in batches is bursty by construction, and a
	// burst of one turns that into an error rather than into a wait.
	//
	// It is also the most one call may cost (`grpcx.Cost`): an AddMany of a
	// hundred rows is a hundred calls, and one that costs more than the burst
	// is refused however long its caller waits. A deployment that takes
	// AddManys of its schema's largest sets a burst at least that large.
	Burst int `yaml:"burst"`
}

// Limits reports whether a limit was configured at all.
func (c LimitConfig) Limits() bool {
	return c.Rate > 0
}

// BurstOr is the burst that was configured, or one second's worth of the rate.
func (c LimitConfig) BurstOr() int {
	if c.Burst > 0 {
		return c.Burst
	}

	return max(1, int(math.Ceil(c.Rate)))
}

// Limiter counts the calls of one caller, or is nothing if the configuration
// named no rate.
//
// Each call of it is a new count, so a server asks once and hands the one to
// both [grpcx.LimitUnary] and [grpcx.LimitStream].
//
// The nil is written out rather than returned as a typed one, since a typed nil
// in an interface is not nil and [grpcx.Limit] reads it as a limiter that
// refuses to answer.
func (c ServerConfig) Limiter() grpcx.Limiter {
	if !c.Limit.Limits() {
		return nil
	}

	return grpcx.NewLimiter(c.Limit.Rate, c.Limit.BurstOr())
}

// KeepaliveConfig is when a connection is hung up on and when it is asked
// whether it is still there. Every duration is left to gRPC if it is zero.
type KeepaliveConfig struct {
	// MaxConnectionIdle closes a connection that has had no call for this
	// long.
	MaxConnectionIdle time.Duration `yaml:"max_connection_idle"`
	// MaxConnectionAge closes a connection this long after it was opened,
	// whatever it is doing. Behind a load balancer that only balances new
	// connections, this is what makes it balance anything at all.
	MaxConnectionAge time.Duration `yaml:"max_connection_age"`
	// MaxConnectionAgeGrace is how long a call has to finish once the
	// connection it is on has reached its age. It is refused with no age,
	// which no connection then reaches.
	MaxConnectionAgeGrace time.Duration `yaml:"max_connection_age_grace"`

	// Time is how long the server waits before asking an idle connection
	// whether it is still there, and Timeout is how long it waits for the
	// answer before hanging up.
	Time    time.Duration `yaml:"time"`
	Timeout time.Duration `yaml:"timeout"`

	// MinTime is how often a client may ask the same of the server. One that
	// asks more often is hung up on, which is what "too_many_pings" means.
	// Keep it below what the clients are configured with.
	MinTime time.Duration `yaml:"min_time"`
	// PermitWithoutStream lets a client ask while it has no call in flight.
	PermitWithoutStream bool `yaml:"permit_without_stream"`
}

// Validate refuses what this block cannot do as it was told. A negative
// [ServerConfig.Timeout] is not such a value: it is how a deployment says no
// cap.
func (c ServerConfig) Validate() error {
	return first(
		negative("max_recv_msg_size", c.MaxRecvMsgSize, "gRPC's own limit, 4 MiB"),
		negative("max_send_msg_size", c.MaxSendMsgSize, "no limit"),
		c.Limit.check(),
		checkOrigins(c.Http.Origins),
		c.Keepalive.check(),
	)
}

func (c LimitConfig) check() error {
	// Written so that not a number, which compares as nothing, is refused too.
	if !(c.Rate >= 0) || math.IsInf(c.Rate, 0) {
		return fmt.Errorf("limit.rate: %v is no number of calls a second; say zero, which is no limit, or more", c.Rate)
	}
	if err := negative("limit.burst", c.Burst, "one second's worth of limit.rate"); err != nil {
		return err
	}
	if c.Burst > 0 && !c.Limits() {
		return fmt.Errorf("limit.burst: %d with no limit.rate limits nothing; say a rate above zero, or leave the burst out", c.Burst)
	}

	return nil
}

func (c KeepaliveConfig) check() error {
	const grpcs = "gRPC's own"
	if err := first(
		negative("keepalive.max_connection_idle", c.MaxConnectionIdle, grpcs),
		negative("keepalive.max_connection_age", c.MaxConnectionAge, grpcs),
		negative("keepalive.max_connection_age_grace", c.MaxConnectionAgeGrace, grpcs),
		negative("keepalive.time", c.Time, grpcs),
		negative("keepalive.timeout", c.Timeout, grpcs),
		negative("keepalive.min_time", c.MinTime, grpcs),
	); err != nil {
		return err
	}
	if c.MaxConnectionAgeGrace > 0 && c.MaxConnectionAge == 0 {
		return errors.New("keepalive.max_connection_age_grace: " + c.MaxConnectionAgeGrace.String() +
			" with no keepalive.max_connection_age is time after an age no connection reaches; say an age, or leave the grace out")
	}

	return nil
}

// ListenAddr is where to listen, which is [DefaultAddr] when nothing was
// written down.
//
// It is answered here rather than written into the field once the file has been
// read, so that it cannot be answered at the wrong moment: a pass that fills in
// defaults runs either before the environment is read, where it is undone, or
// after, where it undoes it.
func (c ServerConfig) ListenAddr() string {
	if c.Addr == "" {
		return DefaultAddr
	}

	return c.Addr
}

// CallTimeout is how long a call that arrived without a deadline is given, in
// the terms [grpcx.WithDeadline] is told it in -- where what is not positive
// caps nothing.
func (c ServerConfig) CallTimeout() time.Duration {
	if c.Timeout == 0 {
		return grpcx.DefaultTimeout
	}

	return c.Timeout
}

// Closed names the methods this server does not serve to a caller: the general
// writes, unless [ServerConfig.AllowGeneralWrites] serves them.
//
// Which methods those are is the schema's to say, so it is handed in: the app's
// generated `pd.GeneralWrite`. Nil closes nothing. A server with the services
// of two apps hands in a function that asks both, since each knows its own
// app's and an app left out has its general writes open.
func (c ServerConfig) Closed(general func(method string) bool) func(method string) bool {
	if c.AllowGeneralWrites {
		return nil
	}

	return general
}

// GrpcOptions is what the configuration says about the server itself, as
// opposed to what every call goes through, which is `grpcx`.
//
// # Why it answers with an error
//
// Because of the first option it builds. TLS is a certificate that has to be
// read, and one that cannot be read is a server that must not start. Everything
// else here is a number, and one that means nothing is refused
// ([ServerConfig.Validate]).
//
// It did not always. `ServerConfig.Tls` was a block a deployment could write and
// **nothing read it** -- not this function, not the template `pd new` writes,
// not payday's own test app. A deployment that configured a certificate got a
// plaintext listener and no complaint, which is the direction that is not
// noticed: the port answers, the calls work, and the traffic is in the clear
// until somebody looks at a capture.
//
// So the error is the point rather than a cost of the change. An app cannot
// take the options without being handed the reason it has none.
func (c ServerConfig) GrpcOptions() ([]grpc.ServerOption, error) {
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("server.%w", err)
	}

	// Before the rest, so that a certificate that cannot be read stops the
	// server before anything else about it is decided.
	//
	// Unconditional: `Credentials` answers with insecure credentials when
	// nothing said anything, which is what `grpc.NewServer` does by default --
	// so passing it always is the same server, and the branch that would have
	// decided whether to pass it is a branch that can be wrong.
	//
	// Its error is not wrapped: it already names the key under `tls`, and one
	// more "tls:" in front of that would name it twice.
	creds, err := c.Tls.Credentials()
	if err != nil {
		return nil, err
	}

	opts := []grpc.ServerOption{grpc.Creds(creds)}
	if v := c.MaxRecvMsgSize; v > 0 {
		opts = append(opts, grpc.MaxRecvMsgSize(v))
	}
	if v := c.MaxSendMsgSize; v > 0 {
		opts = append(opts, grpc.MaxSendMsgSize(v))
	}
	if v := c.MaxConcurrentStreams; v > 0 {
		opts = append(opts, grpc.MaxConcurrentStreams(v))
	}

	k := c.Keepalive
	if k.MaxConnectionIdle > 0 || k.MaxConnectionAge > 0 || k.MaxConnectionAgeGrace > 0 || k.Time > 0 || k.Timeout > 0 {
		opts = append(opts, grpc.KeepaliveParams(keepalive.ServerParameters{
			MaxConnectionIdle:     k.MaxConnectionIdle,
			MaxConnectionAge:      k.MaxConnectionAge,
			MaxConnectionAgeGrace: k.MaxConnectionAgeGrace,
			Time:                  k.Time,
			Timeout:               k.Timeout,
		}))
	}
	if k.MinTime > 0 || k.PermitWithoutStream {
		opts = append(opts, grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             k.MinTime,
			PermitWithoutStream: k.PermitWithoutStream,
		}))
	}

	return opts, nil
}

// Guard is what a row a Watch sends is held to.
//
// It exists so that there is **one** place. A stream makes a read on its
// subscriber's behalf that no interceptor sees, so it checks by hand what the
// transport checks by interceptor, and the two are only ever in step if they
// are given the same values -- written out twice they will disagree, and the
// direction they disagree in is the one where the stream allows more.
//
// The policy is a parameter because it is not configuration: it is a thing an
// app builds, and the interceptor takes it the same way.
//
// The public set is not, for the same reason, and is not a parameter either:
// set [resource.Guard.Public] on what this answers, to the value the
// authentication interceptor is given. A second parameter would have broken
// every app's `serve.go` on upgrade; left unset it names no method, so an app
// that never sets it reads nothing for a caller with no credential.
//
// Nor is [resource.Guard.Closed] filled in. What this configuration closes is
// writes ([ServerConfig.Closed]), and the guard is asked only of the Get or the
// List a row is read by. An app that closes one of those to its callers sets
// the field to the function it gives [grpcx.ClosedUnary], so that no stream or
// search reads it for them either.
func (c ServerConfig) Guard(p gate.Policy) resource.Guard {
	return resource.Guard{Policy: p}
}
