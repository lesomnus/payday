// Package relation asks an external relationship engine -- SpiceDB, OpenFGA,
// anything Zanzibar-shaped -- whether the caller may do an action to an
// object, one object at a time, for reads and for writes alike.
//
// An adapter implements [Checker], one method. What generated code calls is
// a [Guard], made once with [New] from the adapter, its [Options] and the
// app's generated name table (`pd.RelationNames`), and asked once per
// response or write with every object it touches, so an adapter answers with
// one bulk call to its engine.
//
// # What it guarantees
//
// The engine can only narrow. It is asked about objects a call has already
// reached past the tenant wall, the gate and every other rule payday applies,
// so a no hides or refuses and a yes opens nothing those closed. A failure is
// not an answer: a Checker's plain error or panic is Unavailable, a slow one
// is DeadlineExceeded, a Guard with every slot taken answers
// ResourceExhausted, and an answer of the wrong length is Unavailable rather
// than read as a yes for the items it left out. The whole call is refused;
// nothing is let through because the engine could not say.
//
// It calls a Checker inside the protections an admission policy is called
// inside, and through the same code, so the two cannot drift apart. The Query
// carries a copy of the frame with the rows' secrets removed. Context values,
// including transport credentials, are withheld; cancellation and the
// deadline remain. The deadline bounds the caller even when a Checker ignores
// cancellation, and the concurrency limit bounds the abandoned workers. An
// adapter keeps its own client credentials outside the call, has no side
// effects and honors cancellation.
//
// Items of entities [Options.Entities] does not name, and calls of methods
// [Options.Skip] says yes to, are allowed without asking: no slot, no copy,
// no call. One (action, object) asked twice in a call is put to the Checker
// once.
//
// # How it differs from admission
//
// `admission` asks whether a write that is permitted may commit from the
// state of its row: a released revision cannot be changed, an author cannot
// approve their own. It sees the request and the row before and after, inside
// the transaction, and is never asked about a read. This package is the
// permission itself -- may this subject do this to this object -- which is a
// question about reads as much as writes, and needs only who, what and which
// object. So an Item carries no request, and a read's Item carries no row
// unless [Options.Values] says to: reads outnumber writes, a row copied and
// redacted for every one of them is a cost paid for nothing when the answer
// is by identifier, and every value handed over is one more an adapter holds.
//
// # Names
//
// What the engine is told an object's type is, is the entity's table name:
// its message's name in lower case, without the package (`app.Robot` is
// `robot`, `shared.Thing` is `thing`). A relation between two objects is
// named by the proto field of the edge (`cell`, not the column `cell_id`); an
// identifier is [pdid.Id.String]; a permission is the [Action]'s value. These
// are the defaults; an adapter's own mapping is for overriding them. The name
// table of an app, [Names], is generated (`pd.RelationNames`) so that the code
// that asks and the code that one day writes tuples use one source, and the
// Guard fills [Item.Type] from it -- no generated caller and no adapter makes
// a type name of its own.
//
// A table name is unique in an app, because ent allows no two types of one
// name, and it is lower-case letters and digits, which an engine's names
// usually take as they are; a pdid name has hyphens, and two packages can
// make it ambiguous.
//
// Renaming a message renames its type. payday moves its own table to the new
// name (`(payday.entity).formerly`); it does not move the tuples an engine
// holds under the old one. The table keeps each entity's earlier types
// ([Names.Formerly]) so that whoever migrates them can find them.
//
// # Rules for what comes later
//
// Checker gets no more methods. Apps and adapters implement it, and a method
// added breaks every one of them. A new capability -- consuming the changes
// to structure, say -- is a new interface of its own. Fields may be added to
// Query and Item.
//
// Action stays open. payday asks [Read], [Add], [Patch] and [Erase], and an
// app may one day ask about an action of its own. An adapter that receives an
// action it does not know must answer no or fail, never yes.
//
// # Logs
//
// A failure is logged at Warn with the method, the caller and the code. A
// refused write is logged at Warn as admission logs one, with the entity,
// object and action. A refused read is not logged: hiding what a caller may
// not see is the ordinary outcome of a read. Request values and rows are
// never logged, nor is a Checker's error text.
package relation

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"time"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/internal/decision"
	"github.com/lesomnus/payday/pdid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Checker answers whether each item of a query is allowed.
type Checker interface {
	// Check answers allowed[i] for q.Items[i]. An error means it could not
	// say, and the whole call is refused.
	Check(ctx context.Context, q Query) (allowed []bool, err error)
}

// Func is a Checker that is a function.
type Func func(context.Context, Query) ([]bool, error)

func (f Func) Check(ctx context.Context, q Query) ([]bool, error) { return f(ctx, q) }

// Query is one call's every object, asked at once.
type Query struct {
	// Frame is the verified caller: a copy, with its rows' secrets removed.
	Frame *frame.Frame

	// Method is the outer RPC, such as `/app.RobotService/List`.
	Method string

	Items []Item
}

// Action is what is done to an object. It is an open type: payday asks the
// four below, and the values may grow. An adapter refuses one it does not
// know.
type Action string

const (
	Read  Action = "read"
	Add   Action = "add"
	Patch Action = "patch"
	Erase Action = "erase"
)

// Item is one object a call touches.
type Item struct {
	Action Action

	// Entity is the full name of the object's message, such as `app.Robot`.
	Entity string

	// Type is the object's type as the engine is told it, from [Names]. The
	// Guard sets it; what a caller puts here is replaced.
	Type string

	Object pdid.Id

	// Previous is the row before a write, and nil for a read and for Add.
	Previous proto.Message

	// Value is the row a write leaves, which an Add's parent edge is read
	// from. A read carries it only with [Options.Values].
	Value proto.Message
}

// Options is configured once, on the Guard both the reads and the writes are
// asked through.
type Options struct {
	// Entities is required: which entities are asked about, as patterns of
	// the grammar `admission.Options.Entities` takes -- app.Robot, app.*, *.*.
	// An empty list and a pattern that matches nothing are refused by [New].
	Entities []string

	// Timeout defaults to two seconds; a shorter caller deadline takes
	// precedence.
	Timeout time.Duration

	// Limit defaults to 32 calls to the Checker outstanding at once. A
	// timed-out Checker that ignores cancellation keeps its slot until it
	// returns. Exhaustion refuses new work.
	Limit int

	// Values hands a read's row to the Checker as [Item.Value]. Without it a
	// read carries the object's identifier alone.
	Values bool

	// Skip says which generated operations are not asked about, by the outer
	// method. A call it says yes to is allowed at once: nothing is copied and
	// no slot is taken. It is called first, on the caller's goroutine, and
	// nothing bounds it: it must be cheap and must not block. Nil skips
	// nothing.
	Skip func(method string) bool

	Log *slog.Logger
}

// Names is one app's name table: what each entity is called to an engine.
// The generated `pd.RelationNames` is an app's. Build one with [NewNames].
type Names struct {
	by       map[string]Name
	domains  map[pdid.Domain]string
	entities []string
}

// Name is one entity's names.
type Name struct {
	// Entity is the full name of its message.
	Entity string

	// Type is its table's name.
	Type string

	// Domain is what its identifiers carry, which a subject or an edge's
	// target is found by.
	Domain pdid.Domain

	// Formerly are the types it had under the names the schema says it had
	// (`(payday.entity).formerly`), whose tuples an engine may still hold.
	Formerly []string

	// Edges are its edges that its own row holds.
	Edges []Edge
}

// Edge is one edge of an entity: the relation it is to the engine.
type Edge struct {
	// Field is the edge's proto field name, which is the relation's name:
	// `cell`, not the column `cell_id`.
	Field string

	// Entity is the full name of the message it points at.
	Entity string
}

// NewNames is the table of `vs`. The slices are copied; the table does not
// change after.
func NewNames(vs ...Name) Names {
	n := Names{by: map[string]Name{}, domains: map[pdid.Domain]string{}}
	for _, v := range vs {
		v.Formerly = slices.Clone(v.Formerly)
		v.Edges = slices.Clone(v.Edges)
		n.by[v.Entity] = v
		n.domains[v.Domain] = v.Entity
		n.entities = append(n.entities, v.Entity)
	}
	sort.Strings(n.entities)
	return n
}

// Entities is every entity in the table, by full name, in order.
func (n Names) Entities() []string { return slices.Clone(n.entities) }

// Type is the type of the entity of that full name.
func (n Names) Type(entity string) (string, bool) {
	v, ok := n.by[entity]
	return v.Type, ok
}

// TypeOf is the type of the entity an identifier is of, read off its domain:
// what a subject or an edge's target is, given only the identifier.
func (n Names) TypeOf(id pdid.Id) (string, bool) {
	e, ok := n.domains[id.Domain()]
	if !ok {
		return "", false
	}
	return n.Type(e)
}

// Edges is the entity's edges its row holds, by field name.
func (n Names) Edges(entity string) []Edge { return slices.Clone(n.by[entity].Edges) }

// Formerly is the entity's earlier types.
func (n Names) Formerly(entity string) []string { return slices.Clone(n.by[entity].Formerly) }

// Guard is what generated code asks through. Construct one per app and
// install it on both the reads and the writes; it may be called concurrently.
type Guard struct {
	checker  Checker
	entities map[string]bool
	skip     func(string) bool
	values   bool
	names    Names
	bound    *decision.Bound
	secrets  decision.Secrets
	log      *slog.Logger
}

// New resolves the options against the app's name table. `secrets` are the
// generated entity secrets, removed from every row a Checker is handed.
func New(checker Checker, o Options, names Names, secrets map[protoreflect.FullName][]protoreflect.FieldNumber) (*Guard, error) {
	if checker == nil {
		return nil, fmt.Errorf("relation: no checker")
	}
	if o.Timeout < 0 || o.Limit < 0 {
		return nil, fmt.Errorf("relation: timeout and limit must be positive")
	}
	if o.Timeout == 0 {
		o.Timeout = decision.DefaultTimeout
	}
	if o.Limit == 0 {
		o.Limit = decision.DefaultLimit
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	selected, err := decision.Select("relation", o.Entities, names.Entities())
	if err != nil {
		return nil, err
	}
	entities := map[string]bool{}
	for _, v := range selected {
		entities[v] = true
	}
	return &Guard{
		checker:  checker,
		entities: entities,
		skip:     o.Skip,
		values:   o.Values,
		names:    names,
		bound:    decision.NewBound(o.Timeout, o.Limit, "relation checker is busy", "relation checker failed"),
		secrets:  decision.Clone(secrets).Withhold(),
		log:      o.Log,
	}, nil
}

// Asks reports whether items of the entity are put to the Checker. It is a
// map lookup, for a caller deciding whether to gather items at all.
func (g *Guard) Asks(entity string) bool { return g.entities[entity] }

// Check answers allowed[i] for items[i], asking the Checker about those it
// asks about at most once, in one call. An error refuses the whole call.
//
// The frame comes from the verified context. A call that has something to
// ask and no frame to ask it for is Unauthenticated; one that has nothing to
// ask -- every item skipped or of an entity not asked about -- is allowed
// without one, as admission allows a call it is not asked about.
func (g *Guard) Check(ctx context.Context, method string, items []Item) (allowed []bool, err error) {
	allowed = make([]bool, len(items))
	if g.skip != nil && g.skip(method) {
		for i := range allowed {
			allowed[i] = true
		}
		return allowed, nil
	}

	// at[i] is which asked item answers items[i], and -1 for one not asked.
	type key struct {
		action Action
		object pdid.Id
	}
	at := make([]int, len(items))
	asked := []Item{}
	index := map[key]int{}
	for i, v := range items {
		if !g.entities[v.Entity] {
			at[i] = -1
			allowed[i] = true
			continue
		}
		k := key{v.Action, v.Object}
		j, ok := index[k]
		if !ok {
			j = len(asked)
			index[k] = j
			asked = append(asked, v)
		}
		at[i] = j
	}
	if len(asked) == 0 {
		return allowed, nil
	}

	f, ok := frame.From(ctx)
	// Captured before the Checker runs: its copies can be changed.
	attrs := []any{"method", method}
	if ok {
		attrs = append(attrs, "actor", f.Actor.String())
		if f.Caller != nil {
			attrs = append(attrs, "caller", f.Caller.Actor.String())
		}
	}
	defer func() {
		if err != nil {
			g.log.WarnContext(ctx, "relation check failed", append(attrs, "items", len(asked), "code", status.Code(err).String())...)
		}
	}()
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "relation check requires an authenticated frame")
	}

	var answer []bool
	err = g.bound.Run(ctx, func() func(context.Context) error {
		q := Query{Frame: g.secrets.Principal(f), Method: method, Items: make([]Item, len(asked))}
		for j, v := range asked {
			v.Type, _ = g.names.Type(v.Entity)
			switch {
			case v.Action != Read:
				v.Previous = g.secrets.Public(v.Previous)
				v.Value = g.secrets.Public(v.Value)
			case g.values:
				v.Previous, v.Value = nil, g.secrets.Public(v.Value)
			default:
				v.Previous, v.Value = nil, nil
			}
			q.Items[j] = v
		}
		return func(bounded context.Context) error {
			vs, err := g.checker.Check(frame.Into(bounded, q.Frame), q)
			if err != nil {
				return err
			}
			if len(vs) != len(q.Items) {
				// Read as a yes for what it left out, a short answer would
				// let through what the engine was never asked to allow.
				return fmt.Errorf("relation: %d answers to %d items", len(vs), len(q.Items))
			}
			// A copy: the Checker may hold on to what it answered with.
			answer = slices.Clone(vs)
			return nil
		}
	})
	if err != nil {
		return nil, err
	}

	for i, v := range items {
		if at[i] < 0 {
			continue
		}
		allowed[i] = answer[at[i]]
		if !allowed[i] && v.Action != Read {
			g.log.WarnContext(ctx, "relation refused", append(attrs, "entity", v.Entity, "object", v.Object.String(), "action", string(v.Action))...)
		}
	}
	return allowed, nil
}
