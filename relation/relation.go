// Package relation asks an external relationship engine -- SpiceDB, OpenFGA,
// anything Zanzibar-shaped -- whether the caller may do an action to an
// object, one object at a time, for reads and for writes alike.
//
// An adapter implements [Checker], one method, and, when its engine can say
// which objects of an entity a caller may read, [Lister] too. What generated
// code calls is a [Guard], made once from the adapter and its [Options] by
// the generated `pd.NewRelations` -- which hands [New] the app's name table
// (`pd.RelationNames`), its secrets and the entities that may be selected.
//
// # Where it is asked
//
// Reads and writes are decided in the generated sink, where the tenant wall
// is, once a Guard is installed on the walled one (`pd.Sink.WithRelations`):
// one installation for both, so there is no state in which one is asked and
// the other is not. The rule is the wall's: narrowing is a predicate, and a
// predicate belongs in the query.
// Before any query a request shapes, a sink method decides which rows of its
// entity the call may match, and a scope met with the wall's keeps every
// other row out of every query the call makes. A refused row is then never
// matched -- not by a filter, an order, a cursor or a page: a List answers
// without it as it answers without a row behind the wall, because it is the
// wall's own read that does not find it. A row read and then dropped could not
// be made to look like one never read; the time it took, and how a page came
// out, would say it was there.
//
// A call that names one row of its own -- a Get, a Patch, an Apply, an Erase
// -- answers a refused read of it as what it is: PermissionDenied
// ([Guard.Unread]), decided before the row is looked for. Decided first, it
// is the same answer whether the row is there, behind the wall, erased or
// never made, so it tells the engine's verdict and nothing of the row. It
// means the engine refused: it is answered of a key the engine was asked
// about, or of the row a name resolved to through the wall, and of nothing
// else. And NotFound by key never tells whether there is a row the caller may
// not read: it is answered of a key the engine let the caller read, or of a
// key that is no identifier, which names no row a Guard ever shows.
// That is the rule Google's API guidance (AIP-193) and Kubernetes give: with
// no permission the answer is PermissionDenied whether or not the resource
// exists, and only with it can it be NotFound. Answering it as NotFound
// instead -- which this package once did, to make a refused row one that is
// not there -- tells a caller that already holds an identifier something that
// is not true, and buys nothing an identifier does not already give away.
//
// A call names the rows of its entity in one of three ways, and each is
// decided its own way:
//
//   - By key -- a Get, a Patch, an Apply, an Erase, a List every filter of
//     which names its row by `ref`, and so a Watch's snapshot. The keys are
//     asked about in one [Guard.Check], before anything is read and whether or
//     not a row has them, so neither the answer nor its time tells, of a key
//     the engine refuses, a row that is there from one that is not -- not
//     even while the engine cannot answer: every such call fails alike. A
//     refused key is PermissionDenied to a Get, a Patch, an Apply and an
//     Erase, and left out of a List. A key that is no identifier of the
//     entity's -- another entity's, a uuid no `pd.Minter()` made, or no key
//     at all -- cannot be named to the engine, and is left out of the call
//     without asking, with the engine answering, failing or out of slots
//     alike: the server behind answers it as a key nobody has, or a malformed
//     one, exactly as with no Guard. Relations need payday identifiers: a row
//     whose key is no identifier is not shown by key, through a filter, by
//     its name, or carried by a select, and a [Lister]'s list of ids is held
//     to the ones that could have been asked about; only a Lister that
//     answers every row shows it, on the adapter's word.
//   - By name -- an alias, a slug. The name is resolved once, to a key,
//     through the wall and the call's decision, and asked about in one Check
//     whether or not it named a row: a name nobody has, or one of a row the
//     wall hides, is asked about as the entity's `pdid.None`, whose answer is
//     not used. A name of a row the wall lets the caller see and the engine
//     refuses is refused as its key would be, PermissionDenied: what that
//     tells is that the name names a row in the caller's own tenant, never
//     which. Any other request reaches the server behind as a key -- the
//     row's, or None's for a name of no row the caller can see, or of a row
//     whose key is no identifier -- so the name is never resolved a second
//     time onto a row nobody asked about, and those names cost alike and are
//     answered alike: as a name nobody has, in the words the server behind
//     has for one. With the engine failing or out of slots every name answers
//     alike, and costs alike in every case.
//   - Neither -- a reference with no key and no whole name: nil, empty, an
//     empty key, a slug with nothing in it, with no tenant, or with a tenant
//     that itself names nothing. It names nothing, and is sent on as it is,
//     unasked, for the server behind to refuse as with no Guard,
//     InvalidArgument; that reads it by the same predicate builder, which
//     reads nothing, and so runs no query and resolves no name for it. A
//     slug's tenant is such a reference too, and is left as it is even where
//     the Guard decides tenants, so the slug's own predicate builder refuses
//     it.
//   - Not at all -- a List with no filters, or with one that names no row of
//     its own. It is narrowed by what the adapter's [Lister] answers,
//     [Guard.Readable], to those keys or to every one; more than [Options.Most]
//     is FailedPrecondition, which depends only on what the caller may read.
//     With no Lister it is refused Unimplemented, the same for every caller
//     and request: there is no way to narrow it that does not read what it
//     must not. An app's own code that lists a selected entity this way needs
//     a Lister, or a set or a scope and [Options.Skip] for its method.
//
// A row of another entity a request names by name -- a filter's `{tenant:
// {alias}}`, a slug's tenant, an edge a Patch moves, a self-edge -- is
// resolved the same way, as the caller would read it: a hidden or absent one
// becomes a reference to its entity's `pdid.None`, which matches nothing. Being
// read through the target's own narrowing, a name of a row a set or an
// account's declared reads keep from the caller now matches nothing where it
// was matched unscoped -- a correction a Guard brings even when it allows
// everything. And an Add that names a row by a name nobody has, and is also
// wrong in another way -- a field after it invalid, a unique value taken --
// may answer that other way where no Guard answered the name not found: the
// name is sent on as a key, which the server behind finds missing later than
// it found the name missing. A name of a hidden row answers the same, so
// nothing is told.
//
// That is what the sink makes of another row's reference. Through the stack
// the gate reads every edge a request can name, through this sink's Get, and
// answers first: an edge to a row the engine refuses the caller a read of --
// by key, or by a name of a row in the caller's tenant -- is then
// PermissionDenied in the words of a refused read of the call's own row
// ([Guard.Unread]), so a caller is not told which of the rows it named was
// refused. A name of no row it can see is the gate's NotFound.
//
// A reference to another row that names nothing -- an edge an Add, an AddMany
// or a Patch sets, a filter's edge, a slug's tenant; empty, an empty key, a
// slug with nothing in it, with no tenant, or with an empty or a malformed
// tenant -- is not resolved and not rewritten, and nobody is asked about it
// as a row to read: it is sent on as it is, as the call's own reference is,
// and the server behind refuses it InvalidArgument in its own words, as with
// no Guard. A write that carries such an edge is still asked of the engine,
// in its own Check, with the edge as a [Link] to the zero identifier; an
// adapter that decides the write by that edge -- as the SpiceDB one does a
// parent it cannot name -- refuses it PermissionDenied before the server
// behind validates the request, as every decision comes before validation.
// Through the gate it is the gate's read of the edge that answers first,
// InvalidArgument; with no gate in front, the engine's verdict on the write
// comes first, and validation after it. Either way it tells nothing of any
// row. The server behind reads such a reference through the target's predicate builder,
// or a check of its key that refuses what that refuses, before it runs any
// statement for it: an Add's and a Patch's edges before anything but the
// edges ahead of them and an Add's transaction, a filter's into a predicate.
// So it resolves no name from it, with a gate in front or not, and with a
// recorder of the previous image or an admission policy installed. A Patch
// whose own row is named by a name reads that row in the sink first, as
// every call by a name does, to decide it.
//
// # What a Guard that allows everything changes
//
// A Guard whose engine allows every item, and whose Lister answers every row,
// answers every request as no Guard does, except in these cases, none of
// which depends on what rows there are:
//
//   - A row whose key no `pd.Minter()` made cannot be named to an engine, and
//     a Guard never shows it: by key, by its name, through a filter, or
//     carried.
//   - A request with two faults may be answered for the other one. An Add
//     that names a row by a name nobody has and is wrong in another way --
//     a field after it invalid, a unique value taken, an edge that names
//     nothing -- may be answered for that other way where no Guard answered
//     the name not found, on a sink with no gate in front or for a named
//     edge the gate does not read: the name is sent on as a key, which the
//     server behind finds missing later than it found the name missing. A
//     name of a hidden row and of a visible one answer the same.
//   - And, a correction rather than a difference: another row's name read
//     through that entity's narrowing -- a set, an account's declared reads
//     -- no longer matches a row they keep from the caller.
//
// A request whose only fault is a reference that names nothing, wherever it
// is in the request, is answered as with no Guard and has the server behind
// run the statements it runs with no Guard; the reference is not asked about
// as a row to read. A write's item still carries such an edge, as a [Link]
// to the zero identifier, which an engine that allows everything allows.
//
// The rows a select carried, or a list's `with`, are the one thing asked
// about after the read ([Guard.Carried]): they are reached through the row's
// own edge, and no part of the request can put a predicate on them -- a
// list's `with` loads its edge with none at all, so they are asked about
// even of an entity the call narrowed already. A refused row of a single edge
// is answered as its reference, and a refused child of a list edge is left
// out -- each what the wall gives -- and so is a row whose key is no
// identifier.
//
// `ResourceService.Watch` reads through no Get of the sink's: it sends the
// images of committed changes, which are on its broker before any subscriber
// is asked about. Its projector, made by the walled sink
// (`Sink.ResourceProjector`) from the scope and the Guard installed on it,
// asks about each image the guard and the scope let through as a read of its
// object, by identifier and by the entity's Get, before the subscription's
// filter is matched against it -- the filter is matched only against what the
// projector answers, so no part of the request puts a predicate on a refused
// image. A refused image is answered as one the scope hides: not sent, with
// no error and no gap. A Guard that cannot answer ends the subscription,
// rather than skip an event the subscriber could not know it missed.
//
// # Writes
//
// A write is asked before it is made, by identifier, as a read is -- in the
// same decision, before any query:
//
//   - A Patch, an Apply and an Erase put the write beside the read in the one
//     Check the call makes of the row it names: `{Read}` and `{Patch}` --
//     an Apply is a Patch -- or `{Erase}`, by key or by a name resolved to
//     one, whether or not a row has it. The read refused, the call is
//     refused as a read, [Guard.Unread], and the write's answer is not used:
//     so a write needs a read, and a caller an engine lets write a row and
//     not read it is told it may not read it. The read allowed and the write
//     refused, the call is PermissionDenied in the write's own message
//     ([Guard.Refused]), before anything is written, recorded or published
//     -- for a row the caller's Get would answer, and for no other: a caller
//     is told it may not write only a row it can read. Of a key the wall
//     hides, a row erased or a key nobody has, the same verdicts keep the key
//     out of the call and it is answered as with no Guard: an engine says
//     read-yes of objects it holds tuples about, which are written when a row
//     is made, so saying PermissionDenied of a hidden key would tell of a row
//     a Get never shows. Whether the caller
//     can see the row is one query, through the scope -- the wall and every
//     other narrowing -- made only on those verdicts. Never PermissionDenied
//     for `pdid.None`, what a name of no row the caller can see is sent on
//     as: that is answered as a name nobody has, always.
//   - An Add is one item, `{Add}`, with the object the caller supplied or
//     the entity's `pdid.None` when the server will mint one, and an AddMany
//     one item a row, all in one Check, refused PermissionDenied naming the
//     first item refused, with nothing written. An engine has no tuples about
//     an object that does not exist yet, so what an adapter decides an Add by
//     is the parent it is put under: an item carries the edges its request
//     sets ([Item.Edges]), a Patch's and an Apply's the edges they move --
//     and the fields of the edges they clear ([Item.Cleared]) -- and
//     the names a request carries of rows the Guard decides are resolved to
//     keys first, and sent on as those keys, so the parent asked about is
//     the parent written. They are resolved so in the Add of every entity,
//     asked about or not, as a Patch's are: the server behind would resolve
//     them again with no regard for what the relations hide. A name of a row
//     the caller cannot see, or of none, is carried as the target's
//     `pdid.None`, and how such an Add is answered is the adapter's first: one
//     that reads None as no parent, as it should, refuses it PermissionDenied
//     -- the same for a hidden row and for none -- and only an Add it allows
//     reaches the server behind, which answers it as a name nobody has. An adapter
//     decides an Add that sets no parent too: an optional parent edge left
//     unset is no edge at all, and an adapter that only checks the parents
//     it is given allows such an Add to everybody.
//
// What a write is allowed is met with the gate and the wall, which run first:
// the gate's reads of an edge's target are reads through this sink, and a row
// the relations refuse is PermissionDenied to them -- by key, or by a name of
// a row in the caller's tenant -- before the write is asked about, as it is
// to a Get. A name of no row the caller can see is still the gate's NotFound. A
// rule about the state of a row -- a released revision cannot be changed --
// is not this package's; see below.
//
// The row an Add or an AddMany answers with is not asked about: it did not
// exist a moment ago, an engine has no tuples about it, and a read of it
// asked would refuse every creation. The server with no wall -- what an
// app's own work and its login read through, with no frame -- is never given
// a Guard, and neither is ent or a `bare` server an app writes through
// directly: writes made around the sink are outside the relations, as such
// reads are.
//
// What a call costs the engine:
//
//   - by key, one Check -- a Patch, an Apply or an Erase too, with the write
//     beside the read in it;
//   - by name, one read to resolve it and one Check, whether or not it named
//     a row; a reference that names nothing, and a key that is no identifier,
//     nothing;
//   - an Add, one Check, and an AddMany one for the whole call -- and each
//     distinct name the request carries of a row the Guard decides, one read
//     and one Check of its own;
//   - an open List, one [Lister] call -- a caller that pages one asks it once
//     a page;
//   - each other row named by name, one read and one Check -- and a
//     reference to one that names nothing, an edge's, a filter's or a slug's
//     tenant, nothing of its own: it is not resolved, and a write that sets
//     such an edge carries it in the write's one Check as a Link to the zero
//     identifier;
//   - one Check more when a select or a list's `with` carried rows of an
//     entity asked about;
//   - a Patch or an Add that points an edge the gate reads, one Check more for
//     the gate's read of its target, unless the edge names nothing -- so an
//     edge named by name is asked about twice in a call, by the gate's read
//     and by the sink resolving the name;
//   - a write the engine lets the caller read and not make, one query more,
//     to see whether the caller can see the row, and no Check;
//   - with a Guard installed, an Add or an AddMany of any entity whose
//     request can name a row the Guard may decide copies its request to
//     resolve the names in it -- all of it, a past event's or fact's
//     `google.protobuf.Any` value included -- whether or not it names one;
//   - a Watch, one Check a named row when it opens, one a snapshot page, and
//     one an event it reads back;
//   - `ResourceService.Watch`, one Check an image the scope lets through, for
//     each subscriber: two for an update that carries its previous image.
//     Those are asked through [Guard.Streamed], on slots of their own, and
//     wait for one up to the timeout: a burst on the stream refuses no read or
//     write. One that cannot get a slot in that time ends its subscription
//     Unavailable; see Streamed.
//
// A name named twice in a call is resolved once.
//
// # What it does not hide
//
//   - That a unique name is taken (AlreadyExists).
//   - While the engine cannot answer or every slot is taken, a malformed
//     request: a call decides its rows before the request is validated, so a
//     Get, a Patch, an Apply, an Erase or an open List that main refuses
//     InvalidArgument answers Unavailable instead. It is
//     the same for every row, and says nothing of any.
//   - Whether a row of a global entity exists, through an edge set by key that
//     the gate does not read.
//   - That a name names a row in the caller's own tenant that it may not
//     read: such a name is PermissionDenied, where a name nobody has, or one
//     only another tenant has, is NotFound. A unique name is told taken by
//     AlreadyExists already, so this adds little; by key, nothing of the kind
//     is told.
//   - The engine's verdict of a key, before the request is validated: a Get,
//     a Patch, an Apply or an Erase naming a key the engine refuses is
//     PermissionDenied where it would be InvalidArgument -- an alias that is
//     no alias, a version that is not the row's, a test that fails. It is the
//     same for every row the key could name, there or not, and says nothing
//     of any. What a layer above the sink refuses before the sink is reached,
//     the gate's compiling of a document, it refuses first; a key that is no
//     identifier is not put to the engine, and is answered as with no Guard.
//   - A write needs a read: a caller the engine lets write a row and not read
//     it is answered as a refused read.
//   - Where a row moved from: a write that moves an edge carries its new
//     target, and one that clears an edge carries the edge's field
//     ([Item.Cleared]), but neither carries the row the edge pointed at
//     before -- a write is asked before the row is read. An adapter that
//     must guard leaving a parent asks a question of the row itself, whose
//     present relations its engine holds.
//   - Writes made around the sink: through ent, or a `bare` server, directly.
//   - How long a write took, on one verdict: a key the engine lets the caller
//     read and not write, of a row the caller cannot see, costs one
//     primary-key lookup more than one it lets it write, though the two
//     answer alike.
//   - On `ResourceService.Watch`, that an event the wall and the scope let
//     through was asked about: a refused image is not sent, but the Check takes
//     the engine's time, and while the engine cannot answer it ends the
//     subscription as an allowed image would. Which event, and anything in it,
//     is not told. The stream's slots are one pool for the deployment, so a
//     subscriber's events also wait while other subscribers' checks, of any
//     tenant, hold them -- how busy the stream is, not what with -- and
//     sustained load from one tenant can end another's stream
//     Unavailable. A computed read resource's own Watch is the app's.
//   - What is recorded about a row: its trail, its past and its access
//     record, read by `AuditService`, `EventService`, `FactService` and
//     `AccessService`, which no relation decides -- behind the wall, and with
//     no `gate.Policy` callable by every holder of the tenant. The trail is an
//     auditor's and is not narrowed by this: an app that installs relations
//     restricts those RPCs to a role in its `gate.Policy`, and answers a
//     resource's history through an RPC of its own that reads the resource
//     through the walled sink before it reads the past; see
//     docs/guide/relationships.md, "The records about a row".
//   - What is read elsewhere: `pd.PastNames`, and app code reading ent or
//     `bare` directly.
//
// # What it guarantees
//
// The engine can only narrow. Its answer is met with the tenant wall, the
// gate and every other rule payday applies, so a no keeps a row out and a yes
// opens nothing those closed. A failure is not an answer: any error a Checker
// or a Lister returns -- a gRPC status included, so an engine client's
// NotFound does not become a hidden row -- and a panic are Unavailable, a slow
// one is DeadlineExceeded, a Guard with every slot taken answers
// Unavailable too, and so is an answer of the wrong length rather
// than read as a yes for the items it left out. The whole call is refused;
// nothing is let through because the engine could not say.
//
// It calls a Checker, and a Lister, inside the protections an admission
// policy is called inside, and through the same code, so the two cannot drift
// apart. The Query and the Listing carry a copy of the frame with the rows'
// secrets removed. Context values,
// including transport credentials, are withheld; cancellation and the
// deadline remain. The deadline bounds the caller even when a Checker ignores
// cancellation, and the concurrency limit bounds the abandoned workers. An
// adapter keeps its own client credentials outside the call, has no side
// effects and honors cancellation.
//
// Items of entities [Options.Entities] does not name, and calls of methods
// [Options.Skip] says yes to, are allowed without asking: no slot, no copy,
// no call. One (action, object) asked twice in a call, with the same edges
// set and the same cleared, is put to the Checker once.
//
// Which entities may be named is the caller's to say, and `pd.NewRelations`
// offers what `pd.Admission` does: the app's entities, its tenant and its
// holder. payday's recording entities -- the trail, the outbox, the past --
// stay in the name table, so an identifier of one can be read back into a
// type, but no pattern selects them, `*.*` included. A row of the trail is a
// consequence of other writes and its identifier is nothing an engine knows,
// so a pattern that reached it would empty the trail without a word. What
// that leaves open is said where it is: a hidden object's records are not
// hidden by this, and who may read them is a role's question.
//
// # Which method
//
// A call is asked about by two methods. [Query.Method] is the outer one: the
// RPC gRPC dispatched, or, when nothing was dispatched, the generated
// operation itself. [Query.By] is that operation, the one that read or wrote
// the objects. [Options.Skip] is asked with the outer one, as
// `admission.Options.Asked` is, so that skipping `/app.RobotService/List`
// skips that RPC and not the List a Watch reads its snapshot through, nor one
// an app's own RPC makes: a skip is safest when it is narrowest.
//
// # How it differs from admission
//
// `admission` asks whether a write that is permitted may commit from the
// state of its row: a released revision cannot be changed, an author cannot
// approve their own. It sees the request and the row before and after, inside
// the transaction, and is never asked about a read. This package is the
// permission itself -- may this subject do this to this object -- which is a
// question about reads as much as writes, and needs only who, what and which
// object, and, for a write, under which parents. So an Item carries no
// request and no row: a read and a write are both decided before the row is
// read, so there is none to hand over, and every value handed over would be
// one more an adapter holds. The two are installed apart and asked apart --
// relations in the sink before any query, admission in the transaction
// after the SQL -- and a write meets both: relations first, for who may;
// admission, for whether the row's state allows it now.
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
// The table also says which edges a row can hang from, nearest first -- its
// set, then the first edge on its way to its tenant -- which are what an
// adapter asks a write that sets one of ([Name.Parents]), and which entities
// a caller can be ([Name.Subject]), whose types are a subject's.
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
// Query, Item and Listing; Listing.Most is one, so that a Lister is told its
// bound rather than guessing it.
//
// Action stays open. payday asks [Read], [Add], [Patch] and [Erase], and an
// app may one day ask about an action of its own. An adapter that receives an
// action it does not know must answer no or fail, never yes.
//
// # Logs
//
// A failure is logged at Warn with the method, the operation, the caller and
// the code. A refused write is logged at Warn as admission logs one, with the
// entity, object and action -- when it is what the caller was answered
// ([Guard.Refused]), and not when the read was refused too, nor when the row
// was one the caller cannot see. A refused read ([Guard.Unread]) is not
// logged: refusing what a caller may not see is the ordinary outcome of a
// read. Request values and rows are never logged, nor is a Checker's error
// text.
package relation

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"time"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/internal/decision"
	"github.com/lesomnus/payday/pderr"
	"github.com/lesomnus/payday/pdid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// errCheckerFailed is any error a Checker returns, which is never its own
// status; see [Guard.Check].
var errCheckerFailed = errors.New("relation: the checker failed")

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

	// Method is the outer RPC, such as `/app.RobotService/Watch`: the one
	// gRPC dispatched, or By when there was none.
	Method string

	// By is the generated operation that read or wrote the objects, such as
	// `/app.RobotService/List` for the snapshot of that Watch.
	By string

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

	// Object is the identifier of the object: for an Add, the one the
	// caller supplied, or the entity's [pdid.None] when the server will mint
	// one -- it does not exist yet either way.
	Object pdid.Id

	// Edges are, for a write, the edges its request sets, in the order of
	// the entity's edges in [Names]: every one an Add sets, the ones a Patch
	// or an Apply moves. Nil for a read and an Erase, which set none. An edge
	// a write clears points at nothing and is not among them; it is in
	// Cleared.
	//
	// They are what an Add is decided by: an engine has no tuples about an
	// object that does not exist yet, so "may add" is a question about the
	// parent the row is put under -- the Cell a Robot is added in. A write is
	// asked before it is made, so they are what the request says, resolved
	// to keys as the rest of the request is, not a row read back.
	Edges []Link

	// Cleared are, for a Patch or an Apply, the fields of the edges its
	// request clears -- a Patch's `<edge>_null`, an Apply's document removing
	// the edge -- in the order of the entity's edges in [Names], and only
	// edges the row itself holds ([Names.Edges]). An edge is in Edges or here,
	// never both: a Patch that sets an edge and clears it in one request
	// clears it, as the server behind does. Nil for a read, an Erase and an
	// Add, which clears nothing.
	//
	// A field and not a [Link]: the edge is left pointing at nothing, and the
	// row it pointed at is not known when the write is asked -- a write is
	// asked before the row is read. What an adapter can ask is a question
	// of the row itself, whose present relations its engine holds: who may
	// take this robot out of its cell. Without it a row detached from its
	// parent carried what one not moved does, and was decided as that.
	Cleared []string
}

// Link is one edge a write sets: the relation the new or moved object will
// have, to the engine, with the object at its other end.
type Link struct {
	// Field is the edge's proto field name, which is the relation's name;
	// see [Edge].
	Field string

	// Entity is the full name of the message the edge points at, and Type
	// what the engine is told it is, from [Names]. The Guard sets Type.
	Entity string
	Type   string

	// Object is the identifier of the row the edge points at. Two values
	// are no row, and an adapter reads each as "not a parent this caller may
	// put anything under":
	//
	//   - the zero identifier, when the request named the row by something
	//     the Guard could not resolve -- a name of a row of an entity it does
	//     not ask about, a key that is no identifier of its entity's, or a
	//     reference that names nothing, which the server behind refuses --
	//     so there is nothing to decide by;
	//   - the target entity's [pdid.None], when it named the row by a name
	//     that names no row this caller can see, which is how the request is
	//     sent on to the server behind, or by that key itself.
	Object pdid.Id
}

// Lister is what an adapter also implements when its engine can say which
// objects of an entity a caller may read -- SpiceDB's LookupResources,
// OpenFGA's ListObjects. Without it, a List of an entity the relations
// decide that names none of its rows is refused: there is no way to narrow
// it that does not read what it must not.
//
// A Lister answers only objects a [Checker] asked about a read of would
// allow, in whatever spelling its engine keeps them: an engine that keeps
// identifiers as strings can hold one object under two spellings -- upper
// case, no dashes -- and the list must not name what the check, which asks
// one of them, would refuse.
type Lister interface {
	// Readable answers the identifiers of the objects of q.Entity the caller
	// may read, or all=true for every one of them. An empty answer with
	// all=false is "none". An error means it could not say, and the whole
	// call is refused.
	Readable(ctx context.Context, q Listing) (ids []pdid.Id, all bool, err error)
}

// Listing is what a [Lister] is asked: which objects of one entity.
type Listing struct {
	// Frame is the verified caller: a copy, with its rows' secrets removed.
	Frame *frame.Frame

	// Method is the outer RPC, and By the generated operation; see [Query].
	Method string
	By     string

	// Entity is the full name of the entity's message, and Type what the
	// engine is told it is, from [Names].
	Entity string
	Type   string

	// Most is how many identifiers the Guard takes before it refuses the List
	// FailedPrecondition: [Options.Most], defaulted. A Lister need not read past
	// one more than it, and must never answer a list it cut short as if it
	// were whole -- one more than Most is how it says "more than you will
	// take". The Guard counts what the Lister answered, before it leaves out
	// what is no identifier of the entity's: more than Most answers is
	// FailedPrecondition, whatever they are. Zero is a Listing no Guard made,
	// which a Lister reads as [DefaultMost].
	Most int
}

// Options is configured once, on the Guard both the reads and the writes are
// asked through.
type Options struct {
	// Entities is required: which entities are asked about, as patterns of
	// the grammar `admission.Options.Entities` takes -- app.Robot, app.*, *.*
	// -- matched against the entities [New] is told may be selected. An empty
	// list and a pattern that matches nothing are refused by [New].
	Entities []string

	// Timeout defaults to two seconds; a shorter caller deadline takes
	// precedence.
	Timeout time.Duration

	// Limit defaults to 32 calls to the Checker outstanding at once. A
	// timed-out Checker that ignores cancellation keeps its slot until it
	// returns. Exhaustion refuses new work. The resource stream's checks have
	// as many slots again, of their own, and wait for one up to Timeout
	// ([Guard.Streamed]).
	Limit int

	// Most is how many identifiers a [Lister] may answer for one entity
	// before a List is refused FailedPrecondition, rather than read by a
	// predicate of that many keys. Zero means 5000; a negative one is refused
	// by [New]. What it is held to is the caller's own readable set, never a
	// row they may not read.
	Most int

	// Skip says which calls are not asked about, by the outer method
	// ([Query.Method]): the RPC gRPC dispatched, or the generated operation
	// when there was none. A call it says yes to is allowed at once: nothing
	// is copied and no slot is taken. It is called first, on the caller's
	// goroutine, and nothing bounds it: it must be cheap and must not block.
	// Nil skips nothing.
	//
	// It turns the relations off for that call entirely, not for one check
	// of it: its reads and its writes are not asked about, the names its
	// request carries are not resolved by them, and, under an RPC gRPC
	// dispatched, neither are the reads made inside it -- the gate's of an
	// edge's target, an app's own. A call made in process has no outer RPC,
	// and each generated operation inside it is its own method.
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

	// Parents are the fields of the edges a row of it can hang from, nearest
	// first: its set, the edge at field 3, when it declared one, then the
	// first edge on its way to its tenant -- the tenant for most, the robot
	// for a joint that reaches its tenant through one -- each once, and each
	// an edge its own row holds. Empty for an entity with none: a global
	// one, the tenant itself, one that names its tenant by a column.
	//
	// They are what an adapter asks an Add of -- the row does not exist yet,
	// and the row it is put under does -- and a move; and they tell it which
	// edges a write clears ([Item.Cleared]) take the row out of a container,
	// rather than unset an edge that is none. The parent of a write is the
	// nearest of them its item sets: a robot added with a cell is under
	// the cell, and one added with none, its set being optional, under its
	// tenant. An Add that sets none of them has no parent to ask. An edge the
	// item sets that points at no row (see [Link]) is that write's parent all
	// the same, and refuses it: it does not fall through to the next, or
	// naming a cell that does not exist would add a robot under its tenant.
	Parents []string

	// Subject says a caller can be a row of it: a frame's actor is one, so an
	// adapter that names actors to an engine can hold this entity's type to
	// the engine's rules when it is made rather than on a request.
	Subject bool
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
		v.Parents = slices.Clone(v.Parents)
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

// Parents is the fields of the edges a row of the entity can hang from,
// nearest first, and none for none; see [Name.Parents].
func (n Names) Parents(entity string) []string { return slices.Clone(n.by[entity].Parents) }

// Subjects is every entity a caller can be a row of, by full name, in order;
// see [Name.Subject].
func (n Names) Subjects() []string {
	out := []string{}
	for _, e := range n.entities {
		if n.by[e].Subject {
			out = append(out, e)
		}
	}
	return out
}

// Guard is what generated code asks through. Construct one per app and
// install it on the walled sink, which asks it about reads and writes alike;
// it may be called concurrently.
type Guard struct {
	checker  Checker
	entities map[string]bool
	skip     func(string) bool
	lister   Lister
	most     int
	names    Names
	bound    *decision.Bound
	stream   *decision.Bound
	secrets  decision.Secrets
	log      *slog.Logger
}

// New resolves the options against the app's name table. `eligible` are the
// entities a pattern may select, by full name, and each must be in the table;
// the rest of the table is there to be read, not asked about. `secrets` are
// the generated entity secrets, removed from every row a Checker is handed.
//
// An app calls the generated `pd.NewRelations`, which passes all three: the
// secrets and which entities are eligible are known to generated code alone.
func New(checker Checker, o Options, names Names, eligible []string, secrets map[protoreflect.FullName][]protoreflect.FieldNumber) (*Guard, error) {
	if checker == nil {
		return nil, fmt.Errorf("relation: no checker")
	}
	if o.Timeout < 0 || o.Limit < 0 {
		return nil, fmt.Errorf("relation: timeout and limit must be positive")
	}
	if o.Most < 0 {
		return nil, fmt.Errorf("relation: most must be positive")
	}
	if o.Most == 0 {
		o.Most = DefaultMost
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
	for _, v := range eligible {
		// Asked about with a type of its own, or not at all: an item with
		// no type would reach the Checker naming nothing.
		if _, ok := names.Type(v); !ok {
			return nil, fmt.Errorf("relation: %s may be selected and has no name", v)
		}
	}
	selected, err := decision.Select("relation", o.Entities, eligible)
	if err != nil {
		return nil, err
	}
	entities := map[string]bool{}
	for _, v := range selected {
		entities[v] = true
	}
	lister, _ := checker.(Lister)
	return &Guard{
		checker:  checker,
		lister:   lister,
		entities: entities,
		skip:     o.Skip,
		most:     o.Most,
		names:    names,
		bound:    decision.NewBound(o.Timeout, o.Limit, "relation checker is busy", "relation checker failed"),
		stream:   decision.NewBound(o.Timeout, o.Limit, "relation checker is busy", "relation checker failed"),
		secrets:  decision.Clone(secrets).Withhold(),
		log:      o.Log,
	}, nil
}

// DefaultMost is [Options.Most] when it is not set.
const DefaultMost = 5000

// Check answers allowed[i] for items[i], asking the Checker about those it
// asks about at most once, in one call. An error refuses the whole call.
//
// `by` is the generated operation asking ([Query.By]). The outer method is
// worked out here, from the context, rather than by each caller: it is the
// RPC gRPC dispatched, and `by` when there is none, which is what a call made
// in process is. One place to get it right, and the generated callers cannot
// each get it a little differently.
//
// The frame comes from the verified context. A call that has something to
// ask and no frame to ask it for is Unauthenticated; one that has nothing to
// ask -- every item skipped or of an entity not asked about -- is allowed
// without one, as admission allows a call it is not asked about.
func (g *Guard) Check(ctx context.Context, by string, items []Item) (allowed []bool, err error) {
	return g.check(ctx, by, items, g.bound.Run)
}

// Streamed is [Guard.Check] for a stream that sends what it reads -- the
// resource stream's projector -- in every respect but how it takes a slot:
// from slots of its own, as many as [Options.Limit] says, and by waiting for
// one, for up to Options.Timeout, rather than failing at once for want of
// one. Past that it is Unavailable, in the busy words Check uses, and
// the subscription ends with it. Options.Timeout then starts again once it
// has a slot, and bounds the Checker: the worst case of one call is a timeout
// waiting and a timeout asking.
//
// Slots of its own, because every subscription is handed each change at the
// same moment and each asks about it: one write seen by more subscribers than
// there are slots took every slot at once, and every Get, List and write the
// sink asked about in that moment -- from any tenant -- was refused
// for want of one. The reverse held too. One number for both pools, because
// nothing yet asks for them to differ, and Limit is already what an operator
// sizes against the engine.
//
// Waiting, because a subscription has no caller waiting on its answer, and a
// burst is over in a moment: refused for want of a slot in that moment it
// ended, and its client subscribed again and listed what it missed -- more
// work for an engine already too busy. Not without bound, because a Checker
// that ignores cancellation keeps its slot until it returns: once every slot
// is so held, nothing else ends the wait -- the context is the stream's, which
// a broker dropping the subscriber does not cancel -- and the subscriber would
// hold a stream that neither sends nor fails.
//
// The slots are one pool for the deployment, served in no order of tenant: a
// tenant whose subscriptions and writes keep them busy long enough can make
// another tenant's check wait past the timeout, and end its subscription.
//
// Separately, a stream that waits is not reading its broker, and one that
// falls behind is dropped by the broker, which the stream answers with its
// own refusal, ResourceExhausted for [pderr.FellBehind]. It finds out once it
// reads again, so it first asks about the events it was holding, up to the
// backlog.
func (g *Guard) Streamed(ctx context.Context, by string, items []Item) (allowed []bool, err error) {
	return g.check(ctx, by, items, g.stream.Wait)
}

// check is Check, taking its slot through `run`.
func (g *Guard) check(ctx context.Context, by string, items []Item, run func(context.Context, func() func(context.Context) error) error) (allowed []bool, err error) {
	method := outer(ctx, by)

	allowed = make([]bool, len(items))
	if g.skip != nil && g.skip(method) {
		for i := range allowed {
			allowed[i] = true
		}
		return allowed, nil
	}

	// at[i] is which asked item answers items[i], and -1 for one not asked.
	//
	// An item is the same question as another only when its edges are too:
	// every row an AddMany mints is asked about as one object, pdid.None,
	// and each under a parent of its own. Keyed by the object alone, the
	// first item's parent answered for every other's. And what it clears:
	// an adapter asks a write that takes a row out of its parent more than
	// one that does not, so the one that does not must not answer for it.
	type key struct {
		action  Action
		object  pdid.Id
		edges   string
		cleared string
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
		k := key{action: v.Action, object: v.Object}
		if v.Action != Read {
			k.edges = linked(v.Edges)
			k.cleared = cleared(v.Cleared)
		}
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
	attrs := []any{"method", method, "operation", by}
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
	err = run(ctx, func() func(context.Context) error {
		q := Query{Frame: g.secrets.Principal(f), Method: method, By: by, Items: make([]Item, len(asked))}
		for j, v := range asked {
			v.Type, _ = g.names.Type(v.Entity)
			if v.Action == Read {
				// A read sets nothing, and clears nothing.
				v.Edges, v.Cleared = nil, nil
			} else {
				// A copy: the Checker may change what it was handed, and
				// the caller's slice is the caller's.
				v.Edges = slices.Clone(v.Edges)
				for k := range v.Edges {
					v.Edges[k].Type, _ = g.names.Type(v.Edges[k].Entity)
				}
				v.Cleared = slices.Clone(v.Cleared)
			}
			q.Items[j] = v
		}
		return func(bounded context.Context) error {
			vs, err := g.checker.Check(frame.Into(bounded, q.Frame), q)
			if err != nil {
				// Whatever it says, it is that the Checker could not say. A
				// status passed on as it is would be the call's answer -- a
				// NotFound from an engine's client would hide a row rather
				// than fail the call -- which is right for an admission
				// policy explaining a refusal and wrong for this, where a
				// refusal is a false. The deadline and the caller going away
				// are the context's and answered as such before this.
				return errCheckerFailed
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

	for i := range items {
		if at[i] < 0 {
			continue
		}
		allowed[i] = answer[at[i]]
	}
	return allowed, nil
}

// refused is what a write the relations refuse is answered with, every write
// of every row alike.
const refused = "relations: this caller may not make this write"

// Refused is the answer to a write the relations refused, `v`, asked by the
// generated operation `by`: PermissionDenied, in one fixed message, logged at
// Warn with the entity, the object and the action.
//
// Generated code answers it only for a write the caller is told was refused:
// of a row its Get would answer, or an Add. Check does not log the writes it
// refuses, because a refused write is not always the answer: beside a refused
// read the call is answered [Guard.Unread], and of a row the caller cannot
// see it is answered as for a row behind the wall, and a Warn that a write
// was refused would tell an operator so when what happened was neither.
func (g *Guard) Refused(ctx context.Context, by string, v Item) error {
	attrs := []any{"method", outer(ctx, by), "operation", by, "entity", v.Entity, "object", v.Object.String(), "action", string(v.Action)}
	if f, ok := frame.From(ctx); ok {
		attrs = append(attrs, "actor", f.Actor.String())
		if f.Caller != nil {
			attrs = append(attrs, "caller", f.Caller.Actor.String())
		}
	}
	g.log.WarnContext(ctx, "relation refused", attrs...)
	return status.Error(codes.PermissionDenied, refused)
}

// unread is what a read the relations refuse is answered with, every row
// alike. Not the write's words: a caller told it may not make a write can
// read the row, and one told it may not read learns nothing of whether there
// is a row to read.
const unread = "relations: this caller may not read this"

// Unread is the answer to a read the relations refused: PermissionDenied, in
// one fixed message that names nothing of what was asked about.
//
// Generated code answers it of a row a call names by key or by a name, when
// the engine refused the read of that key -- never of a key it was not asked
// about -- and decides it before the row is looked for: by key, whether or
// not a row has the key, so it is the same answer for a row that is there,
// one behind the wall, one erased and one never made. A List never answers
// it -- a list does not fail for a row it would not show -- nor does a row a
// select carried, which is reduced as the wall reduces one.
//
// A layer may put words before it, and then it is no longer this answer to
// [IsUnread]: the gate reads an edge's target of each item of an AddMany
// through the sink's Get, and the add rule names an item it refuses by its
// index, `items[1]: relations: this caller may not read this`. The caller
// wrote that item; the prefix tells them which.
//
// It is not logged. A refused read is the ordinary outcome of a read, and a
// Warn for each would be an operator told, over and over, that the relations
// did what they are for.
func (g *Guard) Unread() error {
	return status.Error(codes.PermissionDenied, unread)
}

// IsUnread reports whether `err` is [Guard.Unread]'s answer, exactly: a read
// the relations refused, and not any other PermissionDenied -- nor the same
// words with a prefix, as an AddMany's item carries them. What reads a row
// back to see whether it is still there -- an entity Watch, after a write --
// takes it as a row it can no longer see, and anything else as a failure.
func IsUnread(err error) bool {
	v, ok := status.FromError(err)
	return ok && v.Code() == codes.PermissionDenied && v.Message() == unread
}

// linked is `vs` as a key: two items are one question only when they set the
// same edges to the same objects, in the same order.
func linked(vs []Link) string {
	b := []byte{}
	for _, v := range vs {
		b = append(b, v.Field...)
		b = append(b, 0)
		b = append(b, v.Entity...)
		b = append(b, 0)
		b = append(b, v.Object[:]...)
	}
	return string(b)
}

// cleared is `vs` as a key: two items are one question only when they clear
// the same edges, in the same order. A field name holds no zero byte.
func cleared(vs []string) string {
	b := []byte{}
	for _, v := range vs {
		b = append(b, v...)
		b = append(b, 0)
	}
	return string(b)
}

// outer is the method a call is asked about by: the RPC gRPC dispatched, or
// `by` when there was none.
func outer(ctx context.Context, by string) string {
	if v, ok := grpc.Method(ctx); ok {
		return v
	}
	return by
}

// Readable answers which objects of `entity` the caller may read, asked of
// the [Lister] inside the protections [Guard.Check] asks inside: ids, or
// all=true for every one. An entity not asked about and a call [Options.Skip]
// says yes to are all, without asking.
//
// With no Lister it is Unimplemented, the same for every caller: a List that
// names none of its rows cannot be narrowed without reading what it must not.
// More identifiers than [Options.Most] is FailedPrecondition, for
// [pderr.TooManyReadable]: the request is well formed and would be served to a
// caller who may read less, so it is not InvalidArgument; and it is refused
// again however long the caller waits, so it is not the ResourceExhausted a
// client waits on. What it can do is name the rows.
func (g *Guard) Readable(ctx context.Context, by string, entity string) (ids []pdid.Id, all bool, err error) {
	method := outer(ctx, by)
	if (g.skip != nil && g.skip(method)) || !g.entities[entity] {
		return nil, true, nil
	}
	if g.lister == nil {
		return nil, false, status.Errorf(codes.Unimplemented,
			"relations: a list of %s that names no rows needs a relation.Lister to narrow it; name the rows by ref, or narrow the list by a set or a scope and Skip %s", entity, method)
	}

	f, ok := frame.From(ctx)
	attrs := []any{"method", method, "operation", by, "entity", entity}
	if ok {
		attrs = append(attrs, "actor", f.Actor.String())
		if f.Caller != nil {
			attrs = append(attrs, "caller", f.Caller.Actor.String())
		}
	}
	defer func() {
		if err != nil {
			g.log.WarnContext(ctx, "relation listing failed", append(attrs, "code", status.Code(err).String())...)
		}
	}()
	if !ok {
		return nil, false, status.Error(codes.Unauthenticated, "relation check requires an authenticated frame")
	}

	// Locals, and not the results: a Lister abandoned at the deadline may
	// still answer after this has returned.
	var got []pdid.Id
	var gotAll bool
	err = g.bound.Run(ctx, func() func(context.Context) error {
		q := Listing{Frame: g.secrets.Principal(f), Method: method, By: by, Entity: entity, Most: g.most}
		q.Type, _ = g.names.Type(entity)
		return func(bounded context.Context) error {
			vs, a, err := g.lister.Readable(frame.Into(bounded, q.Frame), q)
			if err != nil {
				// As a Checker's: whatever it says, it could not say.
				return errCheckerFailed
			}
			got, gotAll = slices.Clone(vs), a
			return nil
		}
	})
	if err != nil {
		return nil, false, err
	}
	if gotAll {
		return nil, true, nil
	}
	// Counted as answered, before anything is left out: a Lister that read
	// Most+1 and stopped, as Listing.Most lets it, may have stopped there
	// with one the Guard drops among them, and counted after, what was cut
	// short would read as whole.
	if len(got) > g.most {
		return nil, false, pderr.Refusef(pderr.TooManyReadable,
			"relations: this caller may read more than %d of %s, more than a list can be narrowed to by identifier; narrow it by a set or a scope", g.most, entity)
	}
	// An identifier the Guard could not name to the engine could not have
	// been asked about, and is not one it answers for.
	ids = slices.DeleteFunc(got, func(v pdid.Id) bool {
		_, ok := g.Identifies(entity, v[:])
		return !ok
	})
	return ids, false, nil
}

// Carried asks about the rows `rows` carry -- the rows a select or a list's
// `with` loaded through an edge, at any depth -- and hides those it refuses
// as the wall hides one: a row of a single edge is cleared to its key, the
// reference the server behind answers an edge with when the wall hides its
// target; a row of a list edge is left out, as the server behind leaves out
// a child the wall hides. The rows themselves are not asked about: whoever
// read them decided them before the read.
//
// A message is a row when the name table has its type, and its key is its
// `id`. A row of a single edge that holds nothing but its key is a reference
// already and is not asked about. A row whose key is not an identifier of
// its entity's ([Guard.Identifies]) cannot be named to the engine, and is
// hidden as a refused one is, without asking. One Check for all of it.
//
// Every carried row of an entity asked about is asked about, even of an
// entity the call narrowed by a predicate already: a list's `with` loads its
// edge with no predicate at all.
func (g *Guard) Carried(ctx context.Context, by string, rows ...proto.Message) error {
	if g.skip != nil && g.skip(outer(ctx, by)) {
		return nil
	}
	type held struct {
		row protoreflect.Message
		at  int
	}
	type listed struct {
		parent protoreflect.Message
		field  protoreflect.FieldDescriptor
		rows   []held
	}
	items := []Item{}
	singles := []held{}
	lists := []listed{}
	ask := func(m protoreflect.Message) (int, error) {
		entity := string(m.Descriptor().FullName())
		if !g.entities[entity] {
			return -1, nil
		}
		var key []byte
		if fd := m.Descriptor().Fields().ByName("id"); fd != nil && fd.Kind() == protoreflect.BytesKind {
			key = m.Get(fd).Bytes()
		}
		id, ok := g.Identifies(entity, key)
		if !ok || id == pdid.None(id.Domain()) {
			// What cannot be named to the engine is not shown; nor is a row
			// under the identifier of no row, which only a write around
			// payday's minter makes and which a list's `with` loads with no
			// predicate to keep it out.
			return unnamed, nil
		}
		items = append(items, Item{Action: Read, Entity: entity, Object: id})
		return len(items) - 1, nil
	}

	var walk func(m protoreflect.Message) error
	walk = func(m protoreflect.Message) error {
		var err error
		m.Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
			if fd.Kind() != protoreflect.MessageKind || fd.IsMap() {
				return true
			}
			if _, ok := g.names.Type(string(fd.Message().FullName())); !ok {
				return true
			}
			if !fd.IsList() {
				c := m.Mutable(fd).Message()
				if !carries(c) {
					return true
				}
				at, e := ask(c)
				if e == nil {
					singles = append(singles, held{c, at})
					e = walk(c)
				}
				err = e
				return e == nil
			}
			l := m.Mutable(fd).List()
			v := listed{parent: m, field: fd}
			for i := range l.Len() {
				c := l.Get(i).Message()
				at, e := ask(c)
				if e == nil {
					e = walk(c)
				}
				if e != nil {
					err = e
					return false
				}
				v.rows = append(v.rows, held{c, at})
			}
			lists = append(lists, v)
			return true
		})
		return err
	}
	for _, v := range rows {
		if err := walk(v.ProtoReflect()); err != nil {
			return err
		}
	}
	allowed := []bool{}
	if len(items) > 0 {
		var err error
		if allowed, err = g.Check(ctx, by, items); err != nil {
			return err
		}
	}
	shown := func(at int) bool { return at == -1 || (at >= 0 && allowed[at]) }
	for _, v := range singles {
		if !shown(v.at) {
			reduce(v.row)
		}
	}
	for _, v := range lists {
		// Cleared and written again, rather than truncated: a list left
		// empty is a field not set, as the server behind answers one.
		v.parent.Clear(v.field)
		for _, c := range v.rows {
			if shown(c.at) {
				v.parent.Mutable(v.field).List().Append(protoreflect.ValueOfMessage(c.row))
			}
		}
	}
	return nil
}

// unnamed is where an item of a row that cannot be named to the engine would
// be: it is not asked about, and is not shown.
const unnamed = -2

// Identifies is the identifier `key` is, as an object of `entity`: a payday
// identifier of that entity's domain. Any other key -- a uuid no Minter made,
// or one of another entity's -- names nothing an engine can be asked about,
// and what cannot be named to it is not shown.
func (g *Guard) Identifies(entity string, key []byte) (pdid.Id, bool) {
	id, err := pdid.From(key)
	if err != nil {
		return pdid.Nil, false
	}
	n, ok := g.names.by[entity]
	if !ok || id.Domain() != n.Domain {
		return pdid.Nil, false
	}
	return id, true
}

// Decides reports whether a call of `by` is asked about rows of `entity`:
// the entity is selected and the call is not one [Options.Skip] says yes to.
// A key a call that decides cannot name to the engine is kept out.
func (g *Guard) Decides(ctx context.Context, by string, entity string) bool {
	return g.entities[entity] && (g.skip == nil || !g.skip(outer(ctx, by)))
}

// carries is whether `m`, a row of a single edge, holds more than its key: a
// row the select carried, and not the reference an edge is answered as when
// nobody selected it or the wall hid its target.
func carries(m protoreflect.Message) bool {
	carries := false
	m.Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		carries = fd.Name() != "id"
		return !carries
	})
	return carries
}

// reduce clears `m` to its key: the reference the server behind answers an
// edge with when the wall hides its target.
func reduce(m protoreflect.Message) {
	m.Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		if fd.Name() != "id" {
			m.Clear(fd)
		}
		return true
	})
	m.SetUnknown(nil)
}
