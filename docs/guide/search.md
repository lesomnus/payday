# Search: folding, matching, and the engine contract

Somebody types a fragment -- part of a name, the first eight digits of an
identifier copied from a log, a label's value -- and expects the row. The
`search` package is the two things every answer to that has to agree on: how
text is compared, and what a search engine is asked and must answer. And a
schema says what each entity is found by, which is what a row's document is
made of.

payday builds no index and no engine. An engine is an adapter's: it
implements `search.Engine`, and sections 5 and 6 are what it is handed and
held to. A caller searches with `ResourceService.Search`, which narrows what
it asks an engine to what the caller may read and reads every row back through
the caller's own reads -- or, with no engine, reads each type's `List` itself;
sections 7 to 9. Section 10 is what an app writes to serve it, the browser
sandbox included, and section 11 the command. Section 12 is the queue an app
keeps for an engine's index, section 13 the engine a deployment names and the
loop that keeps its index, and section 14 what a call wrote found before it
answers, and the index made again. The detail is the package comments of
[`search`](../../search) and [`resource`](../../resource); this page is the
shape of it.

---

## 1. Folding

Text is compared **folded**: Unicode NFKC, then lower case. A document is
handed to an engine folded, a query is folded before it is asked, and
`search.Match` compares the two as they are.

```go
fmt.Println(search.Fold("ＡＢＣ"), search.Fold("ｶﾒﾗ"), search.Fold("Größe"))
fmt.Println(search.Fold("ひらがな") == search.Fold("ヒラガナ"))
// Output:
// abc カメラ größe
// false
```

| | one text? |
| --- | --- |
| full-width `ＡＢＣ` and `abc` | yes |
| half-width `ｶﾒﾗ` and `カメラ`, `ｶﾞﾗｽ` and `ガラス` | yes |
| `회의실` decomposed (NFD, as a Mac names a file) and composed (NFC, as a keyboard types it) | yes |
| `ÉCOLE` and `école`; `ﬁ` and `fi`; `①` and `1` | yes |
| `ẞ` and `ß` | yes |
| `ß` and `ss` | no -- that is case *folding*, which this is not |
| `ΣΟΦΙΑΣ` and `σοφιας` | no -- a capital sigma lowers to the medial `σ`, never the final `ς` |
| `I`, `İ` and `i` | yes, all three; the Turkish dotless `ı` is none of them |
| hiragana and katakana, `ひらがな` and `ヒラガナ` | no |
| simplified and traditional Chinese, `说话` and `說話` | no |

The last two take a dictionary, not a normal form. So do stemming, a letter
mistyped, and a word found inside a compound (`의자` in `회의실의자` is found by
a fragment, below, but not as a word): those are an engine's work, done on text
folded this way.

## 2. Matching

`search.Match(mode, text, query)` is the one definition of "matches": how well
a folded text matches a folded query, in one of three modes. The answer is a
degree, better being greater: `Equal` (the whole text), `Prefixed` (its
start), `Contained` (somewhere inside), or `Missed`.

| mode | matches |
| --- | --- |
| `Exact` | the whole text |
| `Prefix` | its start |
| `Contains` | anywhere |
| `Unspecified` (the zero value) | what an engine thinks best; `Match`, which has no words, reads it as `Contains` |

Two rules hold in every mode but `Exact`:

- **A query of one letter matches only at the start.** A letter found in the
  middle of every name is not a search anybody meant. A letter is a rune:
  `의` is one letter, and three bytes.
- **An empty query matches nothing.**

```go
text := search.Fold("Housing")
fmt.Println(search.Match(search.Contains, text, "ous"))
fmt.Println(search.Match(search.Prefix, text, "ous"))
fmt.Println(search.Match(search.Contains, text, "h"))
fmt.Println(search.Match(search.Contains, text, "o"))
fmt.Println(search.Match(search.Exact, text, "housing"))
// Output:
// contained
// missed
// prefixed
// missed
// equal
```

A mode that is none of the four matches nothing, rather than being read as a
wider one.

## 3. The identifier

An identifier is compared as its 32 hex digits with no dashes
(`search.ID`), and a query compared with one has its dashes and white space
taken out first (`search.IDQuery`). A person pastes part of an identifier as a
log wrote it, or as they remember it; where the dashes fell is not something
they know.

A document holds its identifier as the line at `search.IDField` -- field 1,
where every payday entity keeps its key -- and `Line.Match` compares that line
so:

```go
id := pdid.MustParse("0199c3f4-2a10-8abc-8a03-9f2e1c4d5b6a")
line := search.Line{Field: search.IDField, Text: search.ID(id)}

fmt.Println(line.Text)
fmt.Println(line.Match(search.Contains, search.Fold("2A10-8ABC")))
fmt.Println(line.Match(search.Contains, search.Fold("2a108-abc")))
// Output:
// 0199c3f42a108abc8a039f2e1c4d5b6a
// contained
// contained
```

A line at any other field keeps the query's dashes: a tag `E2E-ABC12` is found
by `e2e-abc` and not by `e2eabc`.

These three are `search/example_test.go`, run with the package's tests.

## 4. What an entity is found by

An entity says what a search matches in a row of it, in its `(payday.entity)`:

```proto
option (payday.entity) = {
  domain: 7
  search: {fields: ["id", "alias", "keeper", "labels"]}
};
```

An entity that says nothing is found by no search, and **nothing is generated
for it**: an app that declares no search generates what it did before, byte for
byte, and an entity that declares none is in no table and has no document.

### What may be named

| a field that is | is matched as |
| --- | --- |
| a string -- the header's `alias`, `name`, `desc`, or one of the app's own, with presence or in a `oneof` | its text, folded |
| a `map<string, string>` -- `labels`, or another | each entry's value, folded, under the entry's key as written |
| `id`, the key | its 32 hex digits (`search.ID`) |

Everything else is refused when `pd gen` reads the schema, and the refusal says
what finds it instead:

| refused | because |
| --- | --- |
| a field marked `secret` | it is never answered with, so it has no place in a copy an engine keeps, and a search that matched it would say what it holds a fragment at a time |
| a number, a bool, an enum, a time | it is compared, not read as text: a `List` filters by it |
| bytes other than the key | no text a person types |
| a message (one JSON column), a list, a map of anything but strings | what a row shows, not what it is found by: keep what it is found by flat, in a string field beside it |
| an edge | it names another row, which is found by its own fields: declare `search` there |
| a name that is no field, or no column; a name twice; no name at all | a declaration that would do nothing, or not what it says |

A field marked `personal` may be named: a person is most often looked for by
what they are called. `pd gen` says so once, as a warning, because a search
engine's index then holds the value too, and is a store of personal data that
has to be erased from as the row is.

Fields are named by name, and what a document carries is their **number**: a
field renamed, and named again here, makes the same document, so an index stays
right across the rename.

### Which entities may declare it

The app's own, its tenant and its holder -- what a relation may select. payday's
tenant and holder are payday's copies, so the app says theirs in an overlay
(see [the schema guide](schema.md#what-paydays-holder-and-tenant-are-found-by));
payday declares none of its own. payday's records -- the trail, the outbox, the
past and the rest -- are refused: each is a consequence of another write, and
what a person looks for is the row it is about. So are an entity in several
tenants' walls at once, since a document is in one tenant, and an entity with
neither a `List` nor a `Get`, whose rows a search could find and never read
back.

### Who finds what is declared

**A field named here is matched for everybody who may read the row.** Which
rows a caller may read is the read path's to say, as it always is; within a row
they may read, every declared field is one a search matches, whoever they are.
An engine does not hide one field from one reader and show it to another. An
app that would hide a field from some callers says so before a search is asked,
by narrowing which fields it asks about; payday has no per-reader declaration
here.

### What is generated

For an app that declares at least one search, `server/pd` holds:

`pd.SearchNames`, a `search.Names`: an entry (`search.Name`) for each entity
that declares one, in order of its type.

| `search.Name` field | |
| --- | --- |
| `Type` | what an engine calls it: the type `pd.RelationNames` gives it, its table's name |
| `Entity` | the full name of its message |
| `Domain` | what its identifiers carry |
| `Fields` | the declared fields, as `search.Field{Number, Name, Map, ID}` |
| `List` | the full name of its `List`, `/app.RobotService/List`; empty with none |
| `ListByRef` | whether that `List` can be filtered by references to its own rows (`list: {by: [{name: "ref"}]}`) |
| `ListFilters` | how many filters, and so references, one `List` request carries |
| `Get` | the full name of its `Get`; empty with none |

The table's types are in `search` rather than generated, as `relation.Names` is
in `relation`: what reads them is payday's own code, which cannot name an app's
types.

`pd.Search<E>Doc(ctx, s bare.Server, v *app.<E>) (search.Doc, error)` for each
such entity, and `pd.SearchDoc(ctx, s, m proto.Message)`, which is the one for
whichever entity `m` is a row of and an error for a row of any other, are the
document of a row:

| `search.Doc` | is |
| --- | --- |
| `Type` | the entry's |
| `ID` | the row's key |
| `Tenant` | the tenant the trail files the row's writes under: the row itself for the tenant; `pdid.Nil` for a `global` entity, and for a row whose way to its tenant names nothing; the edge's for one that holds its tenant directly; its stamp for one that stamps it; and for one that reaches its tenant through another row, that row's, read through `s` -- a statement for each step past the first |
| `Version` | the row's version field, `date_updated`; the zero time for an entity with none |
| `Lines` | a line for each declared field that holds a value, in the order declared: the field's number, the key for a map's entry -- entries in the order of their keys -- and the text folded. The key's line holds `search.ID` of it. An empty value makes no line |

The lines are `search.Name.Lines`, which reads the message by field number and
refuses one of another entity.

**The document is made from whatever message it is given.** A `personal` field
it holds is in the document, and a field a read did not select, or an app's own
layer cleared, is not. Which message a document is made from is its caller's to
decide.

## 5. For somebody writing an engine

`search.Engine` is two methods -- `Write(ctx, ops []Op) error` and
`Find(ctx, q Query) (hits []Candidate, more bool, err error)` -- and gets no
more. An ability beyond them is an interface of its own, which the adapter
implements beside `Engine` and payday finds by asserting for it; fields may be
added to the structs. It is called from many goroutines at once.

### What a document is

A `search.Doc` is one row:

| | |
| --- | --- |
| `Type` | what the row's entity is called to an engine: the type `pd.RelationNames` gives it, its table's name -- `robot` for `app.Robot`. Lower-case letters and digits, unique in an app |
| `ID` | the row's identifier; with `Type`, what the document is found by |
| `Tenant` | the tenant the row is in; the tenant's own identifier for a row of the tenant entity; `pdid.Nil` for a row of an entity in no tenant (`global`) |
| `Version` | what orders two writes of one row: the later one stays (below) |
| `Lines` | the values a search can match, one a line: the field's **number**, the key for an entry of a `map<string, string>` field, and the folded text |

Fields are numbers so that renaming a field leaves an index right. An empty
value has no line. The document holds only what a search matches and is never
shown: the rows are read back.

### Versions

A `search.Op` is a put (`search.Put(doc)`) or a removal
(`search.Remove(type, id, version)`), and both carry a version. **An engine
never lets an older write replace a newer one**: it drops it, and that is not
an error. Two reads of one row can reach the engine in the other order from
the one they read in, and the versions make whichever comes last leave what the
later read saw.

- A removal is a write too: a put older than it is dropped, so a late put does
  not bring a removed row back. The engine remembers a removal's version at
  least as long as an older put of the row can still be on its way.
- Of two writes of one version the later is kept, as OpenSearch's
  `external_gte` keeps it, so writing the same thing again is no conflict.
- Removing a row the engine holds nothing of is not an error.
- An error from `Write` means some ops may not have been applied; they are
  written again, which the versions make safe.

What each version is -- the row's `date_updated` for a put, and for the
removal of a row erased softly, a microsecond past its `date_updated` or its
erasure; past its line and the read for a row that is gone -- is
[section 13](#versions-1). How long an engine must remember a removal is at
least the grace a removal's line is kept for, `search.DefaultIndexGrace`.

### What a query asks

A `search.Query` is the folded text, the mode, a limit, and the types searched
(`[]search.Kind`), each with which of its rows and lines may match:

| `Kind` field | lets through | its zero value |
| --- | --- | --- |
| `Tenants` | rows whose `Doc.Tenant` it has | **nothing** |
| `Readable` | rows whose `Doc.ID` it has | **nothing** |
| `Fields` | lines of the fields it names (`search.IDField` is the identifier) | **nothing** |
| `Keys` | of a map field's lines, those of the keys it names | every key |

`Tenants` and `Readable` are a `search.Set`: every identifier when it says so
(`search.Every()`), or the ones it lists (`search.Only(ids...)`). **The zero
value of a condition is nothing, never everything** -- the shape
`frame.Narrow` and `relation.Lister` answer in, a list beside a flag, so that
the open answer and the closed one are never the same value and a condition
somebody forgot closes a search rather than opening it. A row in no tenant is
reached only where `Tenants` is `Every()`. Keys are the exception because a
key is not a permission: which fields are searched at all is `Fields`.

A type the query does not name is not searched, and a query that names none
matches nothing. A row two of its kinds let through is one candidate.

An engine applies every condition as a filter -- not a score -- and **one that
cannot hold a condition fails** rather than ignore it. Who may read what is
not the engine's to know: the conditions are what it is told, and a caller
reads every candidate back through the ordinary read path, which decides what
is shown.

### What it answers

`Find` answers candidates -- `(Type, ID)` -- in the engine's own order, at most
`Limit` of them, and whether there were more past those. A limit of zero
answers none and says only whether there were any.

**No totals.** Nothing in the contract counts matches: a count includes rows
the caller may not read, and says how many there are.

**An error is never "no candidates".** An engine that cannot answer returns an
error -- a timeout included -- and whoever asked fails the search with it
(`Unavailable`, to a gRPC caller), rather than answer from what came back or
fall back to another answer, empty or slower.

## 6. Testing against it

`pdtest.NewSearchEngine(t)` is an engine for a test, honest until it is told to
lie or to fail; [testing §10](testing.md#10-a-search-engine-for-a-test) describes
it.

## 7. Searching: `ResourceService.Search`

A caller searches with `Search` on `payday.ResourceService`, the service
`Watch` is on: one request, every type that declares a search, and the rows
found.

```go
client := pdpb.NewResourceServiceClient(conn)
res, err := client.Search(ctx, pdpb.SearchRequest_builder{
	Query: "arm-0",
	Types: []string{"app.Robot"}, // every searchable type when empty
}.Build())
if err != nil {
	return err
}
for _, hit := range res.GetHits() {
	row, err := hit.GetValue().UnmarshalNew() // an *app.Robot
	if err != nil {
		return err
	}
	_ = row
}
```

| `SearchRequest` | |
| --- | --- |
| `query` | what was typed; white space around it is not searched for, and one that is nothing else is refused |
| `match` | `SEARCH_MATCH_EXACT`, `_PREFIX`, `_CONTAINS` -- the three of section 2, the same with any engine or none -- or unspecified, what an engine thinks best (with none, `CONTAINS`) |
| `types` | entities by their message's full name, `app.Robot`; every type that declares a search when empty |
| `fields` | fields by name; every declared field when empty. A field is matched in each type searched that declares it |
| `label_keys` | of a `map<string, string>`, the keys whose values are matched; every key when empty |
| `limit` | the most rows answered: 20 when zero, and never more than 100 |

| `SearchResponse` | |
| --- | --- |
| `hits` | the rows -- with no engine best first; with one, the engine's in its order, then those of the types read by their `List`s best first (below) -- each a `SearchHit{value}` -- the row as an `Any`, as a `WatchEvent` carries one: what that type's `Get` answers the caller, every field selected, whichever read found it |
| `more` | there may be at least one more row, past the hits, that the caller may read and that matched (below) |
| `incomplete` | the types not read to the end, or not at all, and why (section 8) |

There is no count and no cursor. A count of what matched would include rows
the caller may not read; a search is for finding one row to pick, and reading
every row that matches is a `List`.

A type or a field the request names that no entity declares searchable is
`InvalidArgument`, naming it. What is searchable is the schema's, so the
answer is the same for every caller, and it comes before anything about the
caller is asked. There is no tenant in the request: a search reads the tenants
a `List` by the same caller reads -- the credential's, as the policy narrows
it -- and a caller narrows a search to one tenant the way it narrows a `List`,
with a credential narrowed to it.

### The path a search takes

A search is a read of each type on the caller's behalf, and the rule is that
of the reads it stands for: **a row leaves only if the caller's own read of
its type would answer it -- that type's `List`, or its `Get` where it has no
`List` -- and as that type's `Get` answers it**, every field selected: a
`List` with no select answers an edge's row whole where a `Get` answers its
reference, so a search asks its `List`s for every field, and a hit is the same
row whichever read found it. Every rule of that read holds, because every row
is read through it.

| | what | why |
| --- | --- | --- |
| 1 | each type is held to the method it is read by, as an interceptor holds a call to it: the credential's grant, what the deployment closed, that it is no download, and the `gate.Policy` | a policy judges the RPC gRPC dispatched, which is `Search`; asked nothing, `Search` would read every type a caller may call it for |
| 2 | with an engine, the tenants the wall would narrow that read to (`frame.Narrow`) are put in the engine's query; every tenant for a `global` type | the wall is a condition, and goes in the query |
| 3 | with an engine, the rows the relations let the caller read (`relation.Guard.Readable`) are put in the query, for a type they decide | narrowing first: rows dropped after the engine answered would show in a page's length and in `more` (payday#338) |
| 4 | with an engine, a type an app's own scope narrows for the caller is not asked of it, and is read by its `List` as with no engine | a scope is no condition a query can say, and a row it hid would be a candidate whose drop a caller can count (below) |
| 5 | the engine answers candidates, a type and an identifier each | |
| 6 | each candidate is read back through the served stack -- its `List` filtered by reference to each, or its `Get` -- as the caller | the index is a copy and may be late; what is shown is what the read path shows: the wall, an app's own scope, the relations, `secret` fields and every layer |

The stack is the one the app serves -- the value it registers for its
entities, every layer on it -- and not the sink beneath, nor a second stack
made for search: a rule added to the served stack is a rule a search keeps.

A type the policy refuses is left out of a search of every type and said
nowhere, as the resource stream reads a refusal as "send nothing"; a search
whose every type is refused is an empty answer, not an error. A type the
request *named* is answered with the refusal itself, which is what its `List`
answers the caller.

### Who a search answers

Step 1 asks again, for each type's `List`, everything decided of a call from
its frame. Two things are decided before there is one, by `auth`, for the
method gRPC dispatched alone, and cannot be asked again for another: whether
the method is served to a caller with no credential (`auth.Public`), and
whether a delegation covers it -- the app's verifier, which for a call it marks
`Delegated` is all that stands between an agent and what its person may do
([representing](representing.md)), and whose proof may be good once. Asked of
`Search`, neither says anything of a `List`. So a search reads only for a
caller whose reads the stack decides in-process, in full:

| caller | a search of every type | a search naming its types |
| --- | --- | --- |
| a holder, calling directly | what each type's `List` answers it | the same |
| a device representing a person, not delegated | what the `List` answers -- the person and the device each asked by the policy and the wall | the same |
| a delegated call (`frame.Frame.Delegated`) | nothing | `PermissionDenied` |
| an account calling as itself (`frame.OfAccount`) | nothing | `PermissionDenied` |
| no credential at all | nothing | `Unauthenticated` |

An account served as one of its memberships is a holder, the first row. So
**a deployment that serves `Search` to anybody, or a delegation that covers
it, finds nothing**: the one would otherwise read every `global` type, whose
wall needs no tenant, for a caller nobody vouched for; the other would read
every type its person may read, for an agent the delegation may have held to
one method. An account calling as itself is in no tenant and reads only what
the layer serving its own method declares; a search declares nothing, and its
reads would be refused further in, as errors. The engine is asked nothing for
any of them.

### What is read on an engine's word

What an engine answers is never shown as it is. A candidate of a type not
asked about, of an identifier no row of that type can have, of a row the
relations do not let the caller read, one answered twice, or one past as many
as were asked for, is dropped before anything is read. A candidate of another
tenant is not: which tenant a row is in is not known until it is read, so a
lying engine can have one read -- through the wall, which answers nothing of
it -- and it is dropped there. The rest are read back, and a candidate not
read back is dropped. For the
three literal modes each row read back is matched again, **as it was read**,
and dropped when it does not match -- which is what makes `EXACT`, `PREFIX`
and `CONTAINS` mean section 2's modes whatever engine is behind. The
unspecified mode takes the engine's word. An engine that fails, takes longer
than three seconds, or panics, fails the search `Unavailable`; no row is
answered, and nothing else is searched in its place.

### What `more` tells

**With no engine**, `more` is whether a row that matched was left out by the
limit. Every row matched is one the `List` answered the caller.

**With an engine**, a type is asked of it only when everything that narrows
the caller's reads of it is in the query: the tenants of the wall, and the
rows the relations let it read. A type whose reads are narrowed for this
caller by anything else -- an app's own `bare.Scope` beside the wall, or a set
(`pd.Grouped`) for a caller its credential holds to some sets -- is searched as
with no engine, by its `List`, to the same caps and with the same reasons in
`incomplete`, and nothing of it is asked of the engine. Which types those are
is decided for each type and each call, from the scope installed on the sink
the stack stands on: the wall and the relations say what the query says;
every other scope is asked for the type in the context the policy gave that
type's read -- before any layer of the app's -- and one that answers a
predicate narrows. A scope `pd.Search` cannot take apart -- one
of the app's that wraps the wall, say -- answers the wall's predicate, and its
types are never asked of an engine: closed rather than open, and visible as a
search that reads them by their `List`s. A set narrows only the callers held
to some; for a caller of every set the type goes to the engine.

The answer of a search of both kinds of type is the engine's first and then
the `List`s': the first candidates that survive the read back (and, in a
literal mode, matching again), in the engine's order; then the rows the
`List`s matched, better first, as with no engine. `limit` is of the whole,
and `more` is whether anything was left out by it, from either part. It is
the same for the same rows every time. What it costs: a type read by its
`List` is pushed past the limit by the engine's hits however well it matched,
and a search naming that type alone finds it.

So **a row the wall or the relations hide is never a candidate**: the query
excludes it. **A row an app's scope hides is never a candidate either**: its
type is not asked of the engine. What the read back can still drop is two
kinds of candidate:

- an entry the index has not caught up with -- a row the caller can read, or
  could a moment ago;
- a row an app's **layer** hides whole, which nothing can know of before it
  is read.

Dropped, a candidate does not take a place: the answer is the first `limit`
candidates that survive, and `more` is whether another survived. The engine
is asked for the limit, one, and 64 more; when fewer than the limit and one
survive and it answered as many as it was asked for, it is asked again, from
the top, for four times as many, up to 1000 candidates read in all, and only
what was not read already is read. With no more than 64 dropped, the hits,
`more` and `incomplete` are what they would be without them, and so is how
many times the engine was asked. A second round happens when more than 64
candidates were dropped, and that is observable as time. Whether the engine
may have more is read from how many it answered, not from its own `more`; a
lie about either can make an answer wrong but not tell of a row the caller
cannot read, and not make a search ask or read past 1000.

**At that cap**, with the engine still answering as many as it was asked for
and too few surviving, the search did not see everything, and `more` is true
-- there may be more -- never false; `incomplete`, which is about a type, says
nothing of it.

**An app that hides whole rows from some readers does it with relations or a
scope, not in a layer.** A row a layer hides is a candidate, and a caller who
can make droppable candidates of its own -- rows of its own that it erases
while the index is a moment behind -- can learn whether that row matches a
guess: with more than 64 of its own matching the guess and dropped, whether
the engine is asked a second time, which it can time, says whether the hidden
row was one more; with nearly 1000, the answer says it, short with `more`
true. Of entries that are only stale the same arrangement tells the caller how
many rows were dropped, and those are rows it could read.

**A scope that hides rows decides from the caller's frame** -- who is
calling, their tenant, their sets, their roles, the scope their token carries
-- which is what it is asked with when a search decides whether an engine may
be asked about a type. A scope that narrows only when a layer has put
something into the context is, to a search with an engine, a layer hiding
rows: asked before the layer, it answers that it narrows nothing, and under
the layer, at the sink, it hides; its rows are candidates, and the limit above
applies to them word for word. An app with such a scope makes it answer from
the frame, or hides those rows with relations. payday can ask a scope only
with what payday knows, the frame as the gate hands it on; what an app's layer
adds to a context on the way down is the app's own, and nothing above the
layer sees it. Asking each scope through the whole stack instead -- a probing
read of every type of every search through every layer, which a relationship
engine's `Lister` would answer twice -- was rejected: every search would pay
for a scope written against what a scope is.

### Limits

| | default | why |
| --- | --- | --- |
| `query` | at most 256 bytes, as sent | a name, a label or an identifier pasted from a log is well under it; it is refused before anything is folded or asked |
| `limit` | 20 when zero; 100 at most, more being clamped as a page is | enough to pick from |
| `types`, `fields`, `label_keys` | 64 each | each is checked against the schema first |
| rows a search reads by a type's `List` -- every type with no engine, a type an app's scope narrows with one | 1000 of a type, 5000 in all | section 8 |
| candidates asked of an engine | first the limit, one and 64; then four times as many, up to 1000 read back in all | the one is what says `more`, the 64 make up for candidates dropped without asking again -- a second round, which shows as time, comes when more than 64 were dropped -- and 1000 bounds what a search reads on an engine's word |
| how long an engine is waited for | 3 seconds in all, under the call's own deadline | a search that waits longer has failed the person typing already |
| calls to an engine one server waits on at once | 64; past it a search is `Unavailable` at once | an engine that ignores its deadline is not waited on, and leaves no more than that many calls running |
| what the rate limit charges (`pd.Cost`) | one call for each type searched | below |

`pd.Cost` charges a search one call for each type it searches -- every type
that declares one when the request names none -- the read of each a caller
would otherwise have made. Not the rows it reads, up to 5000 with no engine:
a cost is charged at once, and one past a deployment's burst is refused for
ever, told to ask for less. A deployment whose burst is below the number of
searchable types has a search of every type refused so, and a search naming
fewer answered. What bounds the rows is the limits above.

With an engine, each scope of the app's on the sink is asked once more for
each type a search asks about -- whether it narrows the caller's reads, before
the engine is asked -- besides the reads themselves; a scope that queries the
database, such as the sets behind `pd.Grouped`, does so twice. With no engine
it is not asked.

### What is recorded

A hit's `value` is an envelope the access record reads (payday#111), as a
`WatchEvent`'s is: an answer that carries a `personal` field -- a robot's
keeper -- is a read of that person, recorded as a `List` that answered the row
would be. **What was typed is recorded nowhere.** The access record keeps a
search's request without its query -- the types, fields and limit say how the
page came to be shown, and what was typed is somebody's name as often as not
-- a search writes nothing to the trail, and no error and no log line a search
makes holds it: an engine's failure is logged in payday's words, never the
engine's, which may repeat the query.

### Wiring it

`pd.Search` is generated for an app that declares a search, and
`pd.Resources` takes what it makes:

```go
guard := c.Server.Guard(policy)
searching, err := pd.Search(stack, guard, nil) // nil: no engine
if err != nil {
	return err
}
walled, _ := app.Find[pd.Sink](stack)
resources, err := pd.Resources(w, walled.ResourceProjector(guard), resource.WithSearch(searching))
```

`stack` is the served stack, standing on the walled sink: the relations
installed on it are what an engine's query is narrowed by. A server given no
search -- an app that declares none -- answers `Search` `Unimplemented`. An
engine reaches it only as the value passed here: a deployment names one in its
configuration, and the value built from that is passed here and to what keeps
its index (section 13).

`searching.Log` is where a search says that its engine failed or that every
call to it the server allows is still waiting, and never what was typed; nil
is `slog.Default()`. Section 10 hands it the server's logger, as the test app
does.

A policy that allows `Search` still has each type's `List` asked of it; a
policy that does not allow `Search` refuses it whole. Over the wire the
relations are asked about a search's reads with `/payday.ResourceService/Search`
as `relation.Query.Method` and `relation.Listing.Method`, the RPC dispatched,
and the type's `List` as `By`. `relation.Options.Skip` is asked with that outer
method, so an app that skips `/payday.ResourceService/Search` has its relations
asked nothing for any read a search makes, and finds rows they refuse: that is
what a skip of an RPC is -- of every read inside it -- and the app has said so.
Skip a type's `List` and that RPC alone is skipped; a search still asks.

## 8. With no engine

An app that hands `pd.Search` no engine is answered by payday itself: for each
type, its `List` -- the served stack's, as the caller, with no filter -- read
page by page, each row matched with section 2's `Match` in the fields asked
about. What is matched is **the row as the `List` answered it**: a field the
app's own layer clears for this caller matches nothing, even when the request
names it.

With an engine, a type an app's own scope narrows for the caller is read the
same way, and said in `incomplete` the same way (section 7).

It is for the browser sandbox, a development server and a test: a few hundred
rows. It splits no words, forgives no typo, and ranks by section 2's degrees
only -- the whole value, then its start, then anywhere -- then by the types'
order, then by each `List`'s own. A deployment with rows to search names an
engine.

What it does not read it says, in `incomplete`; it never cuts a type short
silently:

| reason | |
| --- | --- |
| `REASON_UNFINISHED` | it read 1000 rows of the type, or the 5000 of the whole search ran out, and there were more. Only the rows read were matched. The count is of rows the `List` answered, which are rows the caller may read -- under relations a `List` is narrowed to what the engine lists before its query is built -- so the report says nothing of a row the caller cannot read |
| `REASON_NO_LIST` | the type has no `List`, so there is nothing to read it by; an engine finds it, and it is read back by its `Get` -- unless an app's scope narrows the type for the caller, when the engine is not asked about it either (section 7) |
| `REASON_UNLISTABLE` | its `List` answered `Unimplemented`: relations are installed and their engine cannot list what the caller may read (no `relation.Lister`) |
| `REASON_TOO_MANY` | its `List` answered `ResourceExhausted`: the caller may read more rows than relations narrow a `List` by (`relation.Options.Most`) |

The last two are said for a search of every type. A search that named the
type is answered with the error, as the type's `List` answers it. Any other
error of a `List` fails the search with it. With an engine, the relations are
asked the same question before the engine is, and the same two answers are
said or answered the same way.

## 9. Hiding a field from some callers

**A field an entity declares is matched for everybody who may read the row.**
That is the one rule payday gives. An engine is handed one document of a row
and does not know who is asking, so it cannot match a field for one reader and
not another. With no engine, and in the three literal modes with one, a field
an app's layer clears for a caller is not matched, since the row is matched as
it was read; in the unspecified mode an engine's word stands, and it is.

An app that hides a field from some callers -- a layer that clears a person's
name for whoever may not see it -- hides it from their searches too, in front
of `Search`, by narrowing the fields the request matches. Without that, the
row is answered with the field cleared, but whether it was *found* says what
the field holds, a fragment at a time. A wrapper of the service is the place:

```go
// fieldsHidden is ResourceService with the fields `hidden` taken out of every
// search made by a caller `sees` says no of.
type fieldsHidden struct {
	pdpb.ResourceServiceServer
	hidden []string
	sees   func(ctx context.Context) bool
}

func (s fieldsHidden) Search(ctx context.Context, req *pdpb.SearchRequest) (*pdpb.SearchResponse, error) {
	if s.sees(ctx) {
		return s.ResourceServiceServer.Search(ctx, req)
	}

	// No fields is every field, so the narrowed list is written out in full.
	fields := req.GetFields()
	if len(fields) == 0 {
		fields = declared(req.GetTypes())
	}
	kept := slices.DeleteFunc(slices.Clone(fields), func(f string) bool {
		return slices.Contains(s.hidden, f)
	})
	if len(kept) == 0 {
		// Every field it asked about is hidden from it. Sent on empty, the
		// request would ask about every field instead.
		return &pdpb.SearchResponse{}, nil
	}

	narrowed := proto.CloneOf(req)
	narrowed.SetFields(kept)
	return s.ResourceServiceServer.Search(ctx, narrowed)
}

// declared is every field the types named are found by -- every type's, when
// none is named.
func declared(types []string) []string {
	out := []string{}
	for _, typ := range pd.SearchNames.Types() {
		n, _ := pd.SearchNames.Of(typ)
		if len(types) > 0 && !slices.Contains(types, n.Entity) {
			continue
		}
		for _, f := range n.Fields {
			if !slices.Contains(out, f.Name) {
				out = append(out, f.Name)
			}
		}
	}
	return out
}
```

```go
pdpb.RegisterResourceServiceServer(g, fieldsHidden{resources, []string{"keeper"}, mayFindByKeeper})
```

Two things it must get right, and does: an empty `fields` is every field, so
narrowing it means writing the rest out; and a request left with no field must
not be sent on empty. A field is named across types, so hiding `keeper` hides
it in every type that declares one; an app that must tell them apart narrows
`types` too. The test app's `TestSearchNarrowedByTheGuidesWrapper` runs it:
with it, a robot that matches only by its keeper is not found, and asking by
longer and longer fragments of the keeper's name is answered as it is when
the keeper is somebody else; without it, the keeper is matched for whoever
may read the robot.

## 10. Serving it, and the sandbox

An app `pd new` wrote assembles `ResourceService` in one place,
`Server.Resources` in `cmd/serve.go`, which both the process (`Server.Grpc`)
and the sandbox register. It declares no search, so it serves `Search`
`Unimplemented`; that method ends:

```go
return pd.Resources(s.Watch, walled.ResourceProjector(c.Server.Guard(s.Policy)))
```

Once an entity declares a search and `pd gen` has written `pd.Search`, those
lines become these, and nothing else changes -- the sandbox serves what this
method makes:

```go
guard := c.Server.Guard(s.Policy)
searching, err := pd.Search(s.Walled, guard, nil)
if err != nil {
	return nil, err
}
searching.Log = log.From(ctx)

return pd.Resources(s.Watch, walled.ResourceProjector(guard), resource.WithSearch(searching))
```

`nil` is no engine. `ctx` is the server's, which `Server.Grpc` and the sandbox
hand `Resources`, and `searching.Log` is where a search says its engine failed
(section 7): left nil it is `slog.Default()`, and an app that configured a
logger wants those lines with the rest of its own. The test app's
`cmd/serve.go` is this, with the engine its configuration names in place of
`nil` (section 13).

### The sandbox

The sandbox serves `ResourceService` too, so a page searches as it would
against the process: the same `Server.Resources`, behind the page's own chain.
`pd sandbox init` writes it into `wasm/main.go`; a sandbox written before
adds, in the unary chain after the gate, what publishes a call's changes, and
after the app's services, the service itself:

```go
s.Watch.Unary(),
```

```go
resources, err := s.Resources(ctx, c)
if err != nil {
	log.Fatal(err)
}
pdpb.RegisterResourceServiceServer(srv, resources)
```

`ctx` is the page's, and `c` the `cmd.Config` the sandbox built its server
from.

**A search in the sandbox is always the one with no engine** (section 8).
Nothing in the page can name one: an engine is a service somewhere else, and a
sandbox's answers depending on what that holds would be a sandbox that is not
a reload away from fresh. A few hundred rows are what it is for. Each type is
held to the page's own policy, the one its gate asks, as it is in the process.
Who a search answers is section 7's there too: a caller in the page names
itself (`auth.Plain`), and so has a frame and is answered as a holder is; one
that names nobody is refused `Search` itself, which the page's chain serves to
nobody unnamed, as the process's does.
With no engine, nothing section 7 says of one applies in the page: `more` is
only whether the limit left a match out.

**`Watch` is served there, with no filter.** The page links no filter
language (`resource/resourcecel` is the process's, and 10 MB of the page's
download), so a `Watch` with a filter answers `Unimplemented`, as it does in
any binary that links none. One without a filter is sent what is written in
the page: that is the unary interceptor above, which is what hands a call's
changes to the broker once it has answered. Without it a write publishes
nothing, and every `Watch` the page serves -- an entity's and this one --
would open, say it is ready, and send nothing, ever.

## 11. From the command line

`pdcmd` builds `search` beside an app's entities when one of them declares a
search ([the commands guide](commands.md#search)):

```sh
$ app search arm
TYPE        NAME     ID
app.Robot   arm-01   019ff7c9-8a1e-8c3d-9f07-2b6c1f0a4d51
app.Robot   arm-02   019ff7c9-8a1e-8c3d-9f07-2b6c1f0a4d52
search: app.Machine was not searched to the end: it has no List, and this search could read it only by its List
```

The last line is on stderr: `more`, and each type in `incomplete`, are said
there whatever `-o` is. A deployment that serves no search is said in words
rather than as `Unimplemented`.

## 12. The queue an engine's index is kept from

An engine keeps its documents somewhere the database is not, and a write to
the database and a write to the engine cannot be one transaction: written as
the call goes, one of the two succeeds without the other sooner or later, and
the index is wrong with nothing to say so. So a write does not write to the
engine. It says, in its own transaction, that a row's document is stale -- a
line on the **search queue**, a table of the app's -- and the commit decides for
both: a committed write is always heard of, and a rolled-back one leaves no
line. What takes the lines and writes the engine is section 13; this section is
what writes them.

A line says which row and nothing of it: its type (`search.Name.Type`, the
table's name), its key, and when. The document is to be made again from the
row as it is when the line is taken, so a line carries nothing that could be
out of date, and many writes of one row are many lines asking for one
document.

### Turning it on

An app that will be deployed with an engine says so on the file that says its
package is the app's, with the domain the queue's table takes:

```proto
// proto/app/app.proto
option (payday.app) = {search: {queue: 44}};
```

`pd gen` then copies payday's `SearchStale` (`schema/search/searchstale.proto`)
into `proto/app/payday/` at that domain, on every run, and takes it out on the
first run after the line goes. The number is the app's, as the past's are:
anything in `7`-`247` no entity of the app's and nothing else of payday's it
numbers holds. A queue in an app where no entity declares a search is refused
-- nothing would ever be queued -- and a search declared with no queue is a
search the section 8 way, with no engine, which needs none.

`SearchStale` has no RPC: nothing outside the deployment reads or writes it. It
is not behind the wall, since what takes it has no caller; it is erased hard,
a line taken out being nothing worth keeping; and it is one of payday's records,
like the trail and the outbox, so nothing records a write to it -- no line of a
line -- and no relation or search selects it.

### What is generated

| | |
| --- | --- |
| `pd.SearchRecorder(content audit.Contents) bare.Recorder` | a line for each write and erase of an entity that declares a search -- Add, each row of an AddMany, Patch, Apply, Erase soft or hard -- in the write's transaction, and none of any other entity; each row noted into the call too, for section 14 |
| `pd.Record`, `pd.RecordErased` | also a line for each row they put on the trail that is of an entity that declares a search, in the same transaction -- of a kind kept off the trail too |
| `pd.SearchTenantErased(ctx, db, content, tenant) error` | one line: every document of `tenant` removed |
| `pd.SearchTenantRestored(ctx, db, content, tenant) error` | one line: every document of `tenant` made again from its rows |
| `pd.SearchUnkept(ctx, db, content) error` | with no engine (`content.Search` false), the one line saying an index made before misses what is written from now on; nothing with one. One line however often and by however many processes it is called: it is written at one key, the least of the queue's domain |
| `pd.SearchQueue(db *ent.Client) search.Queue` | the queue as what takes it reads it: `Oldest(ctx, after, n)`, at most `n` lines oldest first, in the order of their keys, after the key `after` (`pdid.Nil` for the head); `Remove(ctx, ids)`, those lines taken out; `Count(ctx)`, how many lines of each kind there are and when the oldest of each was written. No wall |
| `pd.SearchRows(db *ent.Client) search.Rows` | the rows each line names as they are now, for the loop of section 13: each made into its document, or said erased; every row of a tenant, and every row of a type, a page at a time; and how many of a type are not erased (section 14). No wall |

Every one that writes a line writes it only when `content.Search` is true.

### In `serve.go`

The recorder goes in the servers' stack, beside the trail's, and is told by
the trail's content whether the deployment names an engine (section 13):

```go
engine, err := c.Search.Build(ctx)
if err != nil {
	db.Close()
	return nil, err
}
content.Search = engine != nil
rec := bare.Recorders{
	pd.Recorder(content),
	pd.SearchRecorder(content),
	pd.ResourceRecorder(w, c.Watch.Outbox, nil, resource.RecorderOptions{}),
	pd.AccessRecorder(),
}
```

and the `serve` command, once the schema is migrated or checked -- the table
is only known to be there then -- writes the line that says the deployment
runs with no engine, which does nothing when it names one:

```go
if err := pd.SearchUnkept(ctx, s.Ent, s.Contents); err != nil {
	return err
}
```

That is the test app's. A new app keeps no queue, so `pd new` writes none of
these lines; an app that turns the queue on adds them, and `pd doctor` says when an
app that declares one calls `pd.SearchRecorder` nowhere in its own Go. It reads
syntax, so it cannot say whether the recorder is in the stack the servers are
built with, or whether `content.Search` is ever true.

### With no engine, one line

**A deployment with no engine writes no line for what it writes**, by any
path. Every sandbox and development server is one, and a queue nothing takes
would grow by a line a write for as long as it ran. One value says it for every
path -- `audit.Contents.Search`, on the content the trail's recorder and
`pd.Record` are already handed -- because two would be two answers to whether
there is an engine, and a queue fed by the servers' writes and not by a
restore's is an index that misses what was restored.

So the queue is never the history of the rows. And an index an engine made
before is missing what was written meanwhile -- a row added is not in it, and
a row erased, a person forgotten, still is. **So a server built with the queue
and no engine writes one line saying so**, `pd.SearchUnkept`, as `serve`
starts: one, at one key the database keeps to one row, however many times and
however many replicas start. A deployment that names an engine again finds
it at the head of the queue, and **makes its index again from the rows before
anything else** (section 14), then takes it out. A deployment that never named
an engine holds that one line, and its first engine makes an index anyway.

A deployment whose replicas disagree -- some naming the engine and some not --
is not one this says anything about: the line is written as one without starts,
and what it writes after that is missed until the next.

### A whole tenant

An app that takes a tenant out of a deployment whole, or puts one back from its
export, does it beneath the servers, in a transaction of its own, and no
recorder hears of its rows. In that transaction it writes one line:

```go
// Every row of the tenant was deleted in tx.
err := pd.SearchTenantErased(ctx, tx.Client(), s.Contents, tenant)

// Every row of the tenant was written back in tx.
err := pd.SearchTenantRestored(ctx, tx.Client(), s.Contents, tenant)
```

rather than a line a row: one line however many rows, asking for every
document of that tenant to be removed, or made again from its rows. A tenant put back row by row through
`pd.Record` is queued by `pd.Record` already, and needs neither.

## 13. The engine, and the index it keeps

A deployment names its engine in its configuration, and a loop takes the queue
of section 12: for each line, it reads the row as it is now, makes its document
again, writes it -- or its removal -- to the engine, and takes the line out
once nothing on its way can undo that.

### Naming one

An engine is an adapter's, in a module of its own, which registers a name when
it is imported -- as a broker or a lease does:

```go
import _ "example.com/searchadapter" // calls config.RegisterSearch("name", build)
```

The app's configuration carries the block:

```go
Search config.SearchConfig `yaml:"search"`
```

and a deployment names the engine, with what its adapter is told under
`options` -- where it is, who it is there, the certificate authority, the
prefix of its indexes' names, each the adapter's own to define and to read
(`SearchConfig.Decode`, which refuses a key it has no field for):

```yaml
search:
  engine: name
  options:
    addrs: [https://search-0:9200]
    username: app
    password: ${file:/run/secrets/search}
```

**Nothing named is no engine**: a search reads each type's `List` (section 8),
no line is queued, and no index is kept. Unlike a broker, saying nothing is
the answer most deployments want, and it goes wrong loudly -- a large
deployment searches slowly -- rather than quietly. A name the binary has no
adapter for is refused as the process starts, with the names it has; so are
options with no engine. The first contact is tried again for up to ten seconds
while nothing answers, as the database's is.

When configuration is printed, what is hidden is decided by name, as for every
block: under a key that is `token`, `password`, `secret`, `secrets`, `seal`,
`key`, `keys`, `credential` or `credentials`, or that ends in `_token`,
`_password`, `_secret`, `_key` or `_keys`, in any case, a value is redacted,
and everything beneath it at any depth; under `dsn` or a key ending in `_dsn`,
the password in a URL or a `password=` is. One written as `${env:NAME}` or
`${file:/path}` prints as the reference. A value read through a reference is
read once, as the process starts.

The options are the adapter's, so the rule sees only the names the adapter
chose, and two shapes it does not see are printed as written: a secret under a
name in camel case (`apiKey`, `accessToken`), and a password inside an address
(`addrs: [https://app:hunter2@search-0:9200]`). **Whoever writes an adapter**
names each secret it reads so the rule sees it (`password`, `token`,
`api_key`, a `credentials:` block), tells a deployment to write them as
references, and refuses an address that carries credentials, naming the
option they go in. `config/search_test.go` pins both sides of the rule.

The browser sandbox names none and can name none: it links no adapter, and
`sandbox.Register` refuses a server that has an engine.

### The three places it reaches

The engine is one value, built where the server is (section 12's lines), and
it reaches three things that must agree: whether a write is queued
(`content.Search`), the loop that takes the queue, and what a search asks. The
loop indexes every searched type; a search asks the engine only about the
types not narrowed for its caller by more than the query says, and reads the
others by their `List`s (section 7). The loop is in the spin list, and only
with an engine:

```go
if engine != nil {
	s.Index = &search.Indexer{
		Queue:  pd.SearchQueue(client),
		Rows:   pd.SearchRows(client),
		Engine: engine,
		Shape:  search.ShapeOf(pd.SearchNames),
		Log:    log.From(ctx),
	}
	s.Spin = append(s.Spin, s.Index)
	s.Fresh = &search.Fresh{Indexer: *s.Index}
}
```

`Log` is the process's logger, which the loop says what it does in; nil is
`slog.Default()`. `Shape` is what this build makes an index for, and
`s.Fresh` puts what a call wrote in the index before it answers: both are
section 14. And `Server.Resources` hands the same value to `pd.Search` where section 10
has `nil`. The test app keeps it in an unexported field set by `Build` alone,
read with `Server.SearchEngine()`: an engine handed to a built server would
reach the search and not the queue's switch or the loop, which is a search
asking an index nothing keeps.

`pd doctor` says when an app that keeps a queue builds no `search.Indexer`,
builds one without its `Queue`, `Rows`, `Engine` or `Shape`, never hands it to
the spin list, or builds no `search.Fresh`. It reads syntax, so it cannot say whether the engine the loop is
given is the one the other two were.

### How the index follows the rows

`search.Indexer` is a spin loop called `payday.search.index`, which a lease
runs in one process of the deployment. A pass:

1. reads the next lines of the queue, `Batch` of them (256 unless said), from
   where the last pass stopped;
2. asks the engine, if it can say (`search.Reindexer`), whether a new index is
   being filled or there is none;
3. reads each row they name **as it is now**, with no wall -- many lines of one
   row are one read -- through `pd.SearchRows`;
4. writes a put for each row that is there, and a removal for each that is
   gone or erased;
5. and then takes out the lines whose work nothing can undo any more
   (below). A pass that fails takes none out, and the next one does the same
   again.

A document is the row as stored, not what a write changed, so lines taken late,
twice, or by two loops at once -- for a moment around a lease changing hands
-- write what the database says, and a value taken out of a row is taken out
of its document. The loop has no caller, so it reads every tenant's rows; a
document holds every field its entity declares it is found by, a `personal`
one too, and a search reads every candidate back through its caller's reads,
which is what decides what is shown.

**An erased row has no document**, whichever way it was erased: one erased
softly is answered by no `List` or `Get`, so its document is removed; one
erased hard, or removed beneath the servers and put on the trail with
`pd.RecordErased`, is gone.

It looks again every `Every` (a second unless said) when there was nothing to
read, and at once after a pass that read a whole batch. Nothing wakes it
sooner. Every minute, after a swap, and as it starts, it reads the queue from
its head again.

### When a line is taken out

A line is taken out when what was done for it can no longer be undone by a
write already on its way or by a new index being filled:

| line | taken out |
| --- | --- |
| a row that is there (a put), a tenant put back | once done -- unless a new index is being filled, by any process, or the engine has none: then done and kept |
| a row gone or erased (a removal), a tenant taken out by `RemoveTenant` | once done **and older than `Grace`** (five minutes unless said), and not while a new index is filled; until then it is done again each time the loop reads it |
| a tenant put back, while an older line taking it out is still kept | as long as that one is: it is done again before this one each time |
| a tenant taken out, by an engine that can only make its index again | not done until older than `Grace`; then the index is made again, and the line taken out after the swap |
| the deployment ran with no engine (`pd.SearchUnkept`) | after the index is made again and swapped in |
| a type this build does not search | at once, said in the log |
| a kind this build does not know, or one the engine cannot do, or a row whose document could not be read or written by itself | never by this build: **left** (below) |

The grace is longer than any write can be on its way: the loop waits at most a
minute on one call to the engine, `search.Fresh` two seconds, and an adapter
bounds a request that does not heed its context. Section 14 says what it is
for. Doing a line again is safe -- the versions decide what stays -- and costs
a read and a write each minute for each removal's line in its grace.

### Lines left

The loop reads on from the last line it read, so a line it leaves does not
stop the ones behind it. It leaves:

- a line of a kind this build does not know -- a newer build wrote it, during a
  deploy -- for a build that does;
- a line its engine cannot do: a tenant taken out, by an engine that can
  neither remove a tenant nor make its index again; the deployment having run
  with no engine, by an engine that cannot make its index again;
- a row whose document could not be read or written **by itself**: after a
  batch the engine did not take, the loop tries its rows one at a time, and
  when one is taken the ones that were not are left. When the first four are
  not taken either, the engine is taken to be down (below) -- so a dead engine
  costs a pass a batch and four single writes, and a row the engine refuses
  is left -- unless every row the pass tried by itself was refused, where
  nothing tells them from an engine that takes nothing, and the pass fails.

Each is looked at again when the loop reads from the head, every minute. While
there are any, the log says so once a minute, a line for each reason with how
many, and the oldest one's kind, type and age:

```
WARN search: lines of a kind this build does not know are left in the queue, for a build that does   lines=... kind=... oldest=...
ERROR search: a tenant was taken out of the deployment whole, and the engine can neither take out its documents nor make its index again: ...
ERROR search: the deployment ran with no engine named, and the engine cannot make its index again: ...
```

as an error at once for a line the engine cannot do, and as one for any line
left longer than ten minutes. A line the engine cannot do waits for an operator:
the documents taken out, or the index made, with the engine's own tools, and
the line deleted from the queue's table.

### Versions

Every write to the engine carries a version, and the engine keeps what the
newest version wrote (section 5). The versions are chosen so that **a document
made from an older read never replaces one made from a newer**, whichever
lands last:

| write | version |
| --- | --- |
| a put | the row's own `date_updated`, which every write of it stamps: `Add`, `Patch`, `Apply`, a soft `Erase`, an RPC of the app's own through the sink. One state is one version wherever it is read, and a later state a later one |
| a put of an entity with no version field | when the row was read, on the clock of the process that read it |
| the removal of a row erased softly | a microsecond past its `date_updated` or when it was erased, whichever is later -- the row's own state, and nothing else |
| the removal of a row erased softly, of an entity with no version field | a microsecond past the latest of: when it was erased, when the latest line about it was written, and when it was read |
| the removal of a row that is gone | a microsecond past the latest of: when the latest line about it was written, and when it was read |

So the same batch written twice, two loops writing one row, and a put and a
removal of one row in either order all end with what the later read saw. A
clock read for every put would not: two processes' clocks disagree, and of two
reads, the one of an older state can take its time after the other.

The same is why a soft-erased row's removal is versioned by the row alone. A
row put back stamps a new `date_updated` when its write runs; a removal
versioned by the loop's clock -- read while the row was being put back, or by a
loop whose clock runs ahead -- would be newer than the put of the row put back,
and the row would be readable and never found. Versioned by the row, a put of
any state before the erase loses to it, and a row put back after it wins,
whatever the loop's clock says. The microsecond is so that a put at the
version the erase left -- an erase that stamps no `date_updated` -- is older
than the removal rather than tied with it. A row that is gone has no state left,
so its removal is versioned by the clock; its identifier is never written
again, so nothing that follows it is a write it could hide.

What that leaves, each in the package comment of `search` too:

- **An entity with no version field** (the test app's `Joint`, `Reading` and
  `Thing`): its puts, and the removals of its rows erased softly, are versioned
  by clocks. Two reads in one process are in order, but two in two processes
  whose clocks are `d` apart -- a lease changing hands -- may leave the older
  if they were less than `d` apart; and such a row put back within `d` of its
  removal may stay removed. The row's next write, read more than `d` later,
  puts it right. A search reads every candidate back, so a stale
  document finds a row by what it used to hold and shows it as it is. Give an
  entity searched often a `date_updated` if that matters.
- **Clocks of the writers.** `date_updated` is stamped by the process that
  wrote; two writes of one row closer together than two processes' clocks are
  apart can stamp the later state earlier, and its document waits for the next
  write. It is the edge a row's compare-and-swap and a `Watch` have too.
- **A row put back** after its document was removed -- written again beneath
  the servers and recorded with `pd.Record` -- is put at the version it
  carries. If that is not past its removal -- put back with the `date_updated`
  it had, or stamped by a writer whose clock is behind the one that erased it
  -- an engine that still remembers the removal drops it: a row put back is
  stamped with a new `date_updated`, as any write is, or it is found again only
  after its next write.
- **A write beneath the servers that changes a searched field and not the
  version** -- a migration rewriting a column -- is a document of the version
  the one before had; of two writes of one version the later is kept, which is
  why it lands, and two loops reading either side of it may keep the older.

### While the engine does not answer

Writes to the database go on succeeding, and their lines wait in the queue. A
search that asks the engine about any type answers `Unavailable` (section 7),
and does not fall back to the search with no engine. The loop does not stop: a pass that fails is followed by a wait
that doubles from `Retry` (a second unless said) up to a minute, and the log
says

```
WARN search: the index is not kept current; what changed waits in the queue   err=...
WARN search: the index is still not kept current; what changed waits in the queue   for=... err=...
INFO search: the index is kept current again   after=...
```

the first as it begins, the second once a minute while it lasts, the third when
a pass succeeds again -- and then the queue drains. A panic in the adapter is a
pass that failed, not a process that stops. The loop ends the process only
when it was built without its queue, its rows or its engine.

### A whole tenant

A line that says a tenant was taken out of the deployment (`pd.SearchTenantErased`,
section 12) is every document of it removed in one call, which the engine
makes if it implements the optional `search.TenantRemover` --
`RemoveTenant(ctx, tenant)`, beside `Engine` -- in every index it has, one
being filled included. The rows are gone, so nothing is left to name the
documents by one at a time. The line is kept for its grace, and done again
each time it is read, like a row's removal.

An engine that does not implement it, and can make its index again
(`search.Reindexer`), makes it again instead, once the line is older than the
grace -- the new index is made from the rows, and the tenant has none -- and
the line is taken out after the swap. One that can do neither leaves the line
in the queue and says so as an error once a minute (above): the tenant's
documents, personal fields included, stay in the engine -- answering nothing,
since a search reads each candidate back -- until an operator removes them. The
loop says as it starts when its engine cannot remove a tenant, and which of
the two it does instead.

`RemoveTenant` forgets what the engine held of the tenant, removals included,
so a tenant put back from its export (`pd.SearchTenantRestored`) is written
again at the versions its rows carry: every row of every type in it, a page at
a time in the order of their keys, its erased rows as removals. Lines are done
in the order they were written, so a tenant taken out and put back in one batch
ends put back -- and so does each pass that does the two again while the first
is in its grace, since the second is kept as long.

### How far behind

`Indexer.Behind(ctx)` is what the queue holds, two numbers apart: `Lines`,
the lines this build does -- waiting, or done and kept (a removal's within its
grace; any, while a new index is filled) -- and when the oldest was written
(`Behind.Age(now)`); and `Left`, the lines it leaves because of their kind or
what the engine cannot do, and the oldest of those (`Behind.LeftAge(now)`). A
row left because its document could not be written by itself is counted in
`Lines`: only the loop's attempt says it, and its log does.

The loop says once a minute while the oldest line it has not yet read is more
than a minute old, and once when it is not:

```
WARN search: the index is behind the database   oldest=... lines=...
INFO search: the index has caught up with the database
```

and once a minute while a new index has been beside the one that answers for
more than a minute -- a reindex running long, or one that stopped part way,
which only the next reindex removes -- since nothing is taken out meanwhile:

```
WARN search: another index is beside the one that answers, and lines are done and kept in the queue until it is swapped in or removed; ...
```

### Testing with an engine

`searchtest.Named(t, e)` (`config/searchtest`) registers an engine under a name of its own, in the
test binary only, and answers the `config.SearchConfig` that names it; a test
builds its server with that, as a deployment is built:

```go
e := pdtest.NewSearchEngine(t)
b, err := cmd.Build(ctx, cmd.Config{..., Search: searchtest.Named(t, e)})
n, err := b.Index.Pass(ctx) // one pass, by hand
```

pdtest's engine implements `search.TenantRemover` and the abilities of section
14 -- two indexes, the one that answers and one being filled, and the swap; it
starts with an index made for no shape, `""`, which `e.Made(shape)` says
otherwise of and `e.RemoveIndexes(ctx)` takes away. As the contract says an
adapter does, a `Write` or a `RemoveTenant` reaches the indexes there were as
it began, not as it lands -- one held across a `Begin` does not reach the new
index -- and a `Fill`'s `Swap` and `Abandon` act on its own index only: a
second `Begin` removes the first fill's index, whose writes and swap then fail.
A test of an engine that does not have them hides them,
`struct{ search.Engine }{e}`; one with some of them,
`struct{ search.Engine; search.Reindexer }{e, e}`.

## 14. Saved, then searched; and the index made again

### What a call wrote, found at once

The loop takes a line within about a second of its write. A person who saves a
row and searches for it at once would not find it, so a call's own writes are
put in the index **before the call answers**, by an interceptor:
`search.Fresh`. Each row the recorder puts a line on the queue for, it also
notes into the call (`search.Note`), and so does `pd.Record` inside a call --
an RPC of the app's own that writes beneath the servers. Once the handler has
returned without an error, and its transaction has committed, the interceptor
reads those rows as they are now and writes their documents, as a pass would
(`Indexer.Refresh`); only then does the answer go.

```go
var fresh []grpc.UnaryServerInterceptor
if s.Fresh != nil {
	fresh = append(fresh, s.Fresh.Unary())
}
```

and in the chain, inside the gate and the watch's interceptor:

```text
...With(gate.Interceptor(s.Policy)).
   With(s.Watch.Interceptor()).
   WithUnary(fresh...).
   WithUnary(grpcx.ClosedUnary(c.Server.Closed()))
```

Inside the gate, so that only a call that ran is waited on; inside the
watch's, so that a subscriber told of a write who searches for it at once
finds it too.

It is the sooner way, never the only one, and **never the call's failure**:

- It waits at most `Wait` (two seconds unless said), or the call's own
  deadline if that is sooner. An engine that fails, panics or does not answer
  in time is said in the log -- `search: what a call wrote waits for the
  loop` -- and the call answers what its handler answered.
- The queue's lines are left where they are, and the loop takes them as it
  would have: what was written is written again at the same versions, which
  changes nothing, and what was not is written then.
- A call that failed has nothing indexed: its transaction was rolled back. A
  call that wrote more than `Most` rows (500 unless said) has none of them
  indexed here -- not the first 500, which would be a save found in part --
  and the loop does them all. A stream has nothing indexed.

With no engine, `s.Fresh` is nil and nothing is noted.

### Making the index again

An index is made again whole: a new, empty index begun beside the one that
answers, every row of every type written into it -- read as the loop reads
them, with no wall, a page at a time in the order of their keys, at the
versions the loop writes -- and swapped in at once. **A search answers from
the old index until the swap**, and never from neither.

**It happens by itself** as the loop starts, before its first pass, and when
it looks again every minute, when the engine has no index -- a deployment that
has just named one, or one whose indexes were removed under it -- or one made
for another shape, or the queue begins with the line saying the deployment ran
with no engine (section 12). The shape is `search.ShapeOf(pd.SearchNames)`:
payday's document format and each searched type with how its tenant is found
(the row itself, none, a column, or a path of edges, by numbers and domains)
and the number and kind of each field it is found by, as one short value the
engine records with the index. A build that searches one field more, or whose
type moved into a tenant or onto another path to it, is another shape, and
makes its index again as it starts; renaming a field is not. While it does, the passes wait and the lines
written meanwhile are done after, into the new index; what calls write goes on
reaching both indexes through `search.Fresh`. **With no index at all, a search
that asks the engine is `Unavailable`** until the first is swapped in -- not
empty, and not the search with no engine; one whose every type is read by its
`List` (section 7) is answered as it always is. A reindex that fails is tried again after the loop's
back-off, and the old index goes on answering; nothing half-made is left.

**An operator asks for one** with `Indexer.Reindex(ctx)`, which answers once
the new index is swapped in, with how many documents of each type it wrote.
One runs at a time: a reindex holds `payday.search.reindex` on the deployment's
lease (`Indexer.Lease`, the one `spin.lease` names), so one an operator runs
from a command takes turns with the loop's own as a server starts. With
`local` or `none`, the lease holds only within a process, and nothing keeps an
operator's reindex in another process apart from a server's as it starts --
ask the status first.

**No write is missing from the new index**, because of the order things are
read in. The adapter's `Write` reaches the new index from the moment it is
begun, reading which indexes there are as each write begins; and the fill reads
every page after that moment. So whoever writes a row's document either read
the row after the new index was begun, and writes to it, or read it before, and
the fill reads the row later and writes that state or a later one itself. A
write that failed leaves its line, which is taken again after. The versions
make the order they land in not matter. This is why a pass reads the queue
first and leaves the indexes to the engine's `Write`, which reads them last.

**Nothing removed comes back with the swap.** A fill writes what it read, which
may be gone by the time it writes it: a page of a tenant's rows read, then the
tenant taken out whole, then the page written. And a put read before its row
was erased hard, whose `Write` begins after the new index was begun, lands in
it after the removal went to the old one only, and the fill has no row to
remove. Either would be a document of something erased -- personal fields
included -- in the index after the swap, and nothing would remove it. Neither
stays, because of when lines are taken out (section 13): while a fill runs
nothing is taken out; a removal's line stays for its grace; and after the swap
the loop reads the queue from its head and does every line in it again,
against the new index -- the tenant's removal takes out what the fill wrote,
and the row's removal, past the put, lands over it.

What could still go wrong: a put on its way for longer than the grace -- an
adapter that heeds no deadline and has no timeout of its own, or a process
paused mid-write for minutes -- lands after its row's line was taken out. A
search shows nothing of it; `search status` shows a type with more documents
than rows, and `search reindex` is what clears it.

### What the engine has to be able to do

An engine is two methods (section 5). Each ability more is an interface of its
own, which an adapter implements beside `Engine` and payday asserts for; the
package comment of each says what the adapter guarantees.

| interface | | without it |
| --- | --- | --- |
| `search.Reindexer` | `IndexState(ctx)`: whether an index answers, the shape it was made for, and whether another is beside it -- asked as each pass begins while the queue holds lines, and once a minute, so cheap; `Begin(ctx, shape)`: a new, empty index beside it, removing any other beside it, which every `Write` and `RemoveTenant` begun after reaches too, answering a `search.Fill` -- `Write` to it alone, `Swap` it in at once, or `Abandon` it, each acting on that fill's own index and no other | a reindex is refused with `search.ErrUnsupported`; the loop says once, as it starts, that it cannot make the index again, and keeps the index it has current from the queue. An index of another shape, or none, is made with the engine's own tools; the line saying the deployment ran with no engine is left |
| `search.Counter` | `Count(ctx)`: documents of each type in the index that answers | the status says it cannot say |
| `search.IndexRemover` | `RemoveIndexes(ctx)`: every index this deployment made, and no other deployment's | removing is refused with `search.ErrUnsupported` |
| `search.TenantRemover` | section 13; in every index there is, one being filled included | section 13: the index made again, or the line left |

An engine with no index answers `Find` with `search.ErrNoIndex`, which a search
answers `Unavailable`, and takes a `Write` as nothing written. Every write --
`Write`, `RemoveTenant` -- lands within the grace of when it began or not at
all: payday hands each a context with a deadline (a minute in the loop, two
seconds in `search.Fresh`), and an adapter that does not heed one bounds its
requests with a timeout of its own that is shorter.

### How the index stands

`Indexer.Status(ctx)` writes nothing and says, for each type, how many rows the
database holds that are not erased and how many documents the index that
answers holds, if the engine can say (`search.Counter`); the shape of that
index and of this build; the queue (`Status.Behind`): the lines this build
does and the age of the oldest, and the lines it leaves and the age of theirs;
and whether another index is beside it (`Status.Reindexing()`) -- one being
filled, or one a fill that stopped left, which the next reindex removes. A
type whose documents outnumber its rows holds a document of something gone.

### Taking search out

`Indexer.RemoveIndexes(ctx)` removes every index the deployment made in its
engine (`search.IndexRemover`), and then the deployment names no engine. A
server still running with the engine named finds the index gone within a
minute -- at once, if a line is waiting -- keeps every line in the queue while
there is none, and makes an index again; searches that ask the engine are
`Unavailable` until then.

### Commands

payday has no command of its own for these; it gives the functions above, and
the app mounts commands, as it does for `pd.Digests`. The test app's are
`search reindex`, `search status` and `search remove --yes`
(`internal/apptest/cli/search.go`): each builds the server from the
deployment's configuration and calls the indexer's method, so the engine, the
lease and the shape are the ones the serving processes have.
