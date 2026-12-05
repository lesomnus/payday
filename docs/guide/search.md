# Search: folding, matching, and the engine contract

Somebody types a fragment -- part of a name, the first eight digits of an
identifier copied from a log, a label's value -- and expects the row. The
`search` package is the two things every answer to that has to agree on: how
text is compared, and what a search engine is asked and must answer.

payday builds no index and no engine. An engine is an adapter's: it
implements `search.Engine`, and the rest of this page is what it is handed and
held to. The detail is the package comment of
[`search`](../../search); this page is the shape of it.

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

## 4. For somebody writing an engine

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

## 5. Testing against it

`pdtest.NewSearchEngine(t)` is an engine for a test, honest until it is told to
lie or to fail; [testing §10](testing.md#10-a-search-engine-for-a-test) describes
it.
