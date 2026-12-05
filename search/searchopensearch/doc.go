// Package searchopensearch keeps a deployment's search index in OpenSearch: a
// [search.Engine], and every ability `search` asks for beside it, over the
// cluster's HTTP API. OpenSearch with nori, the Korean analyzer Lucene ships,
// which splits what was written and what a person types into the words they
// are made of -- 웹서버 into 웹 and 서버, 의자를 into 의자 -- and the image
// to run it in is `deploy/opensearch`.
//
// It is a module of its own, beside the package whose contract it keeps, so
// that what it needs is in no other `go.mod` and in no binary that names no
// engine; it needs nothing but the standard library and payday -- and otx,
// payday's own, for the log it is handed -- since what it asks of a cluster is
// a handful of calls and no client library is imported.
// An app installs it with one import, in the package its process links and its
// browser build does not:
//
//	import _ "github.com/lesomnus/payday/search/searchopensearch"
//
// and a deployment names it:
//
//	search:
//	  engine: opensearch
//	  options:
//	    addrs: [https://search-0:9200, https://search-1:9200]
//	    username: app
//	    password: ${file:/run/secrets/search}
//	    ca: ${file:/etc/app/search-ca.pem}
//	    index: app
//
// See [Config] for each: among what is refused as the process starts, a
// password to a node over plain `http://` that is not on this host's loopback,
// which would cross the network in the clear, and an `index` ending in `-` or
// `.`. It was moved from loft's own search, which ran it first; what was
// loft's -- its documents, its fields and their weights -- was left there.
//
// # Indexes
//
// One index of each type, behind an alias: a type's documents have their own
// fields, and a search of people asks other things than a search of things.
// Under the prefix `index` names, `app` here:
//
//	app-robot                       the alias of the index of robots that answers
//	app-robot-20261205090000123456  that index: the type, and when its generation was begun
//	app-_20261205090000123456       its generation's marker: what it was made for
//	app-_answering                  the alias every index that answers carries, which a search asks
//	app-_filling                    the alias on the marker of a generation being filled
//
// A generation is one index of each type, made again together and swapped in
// together: Begin makes a marker, an index of a type is made by the first
// write that has a document of it, and Swap moves every alias in one request.
// Begin is told a shape and no types -- a type is known from its documents --
// which is what the marker is for.
//
// Two fills at once, in processes no lease keeps apart, are work wasted and
// nothing worse: a Begin removes every generation beside the one that answers,
// and a Swap removes the one it replaced and no other. The alias on a fill's
// marker is what keeps a Begin and a Swap that act on one generation at once
// from both acting: each takes it off, required to be there, in the request
// that acts, so the cluster lets the first and refuses the second whole.
//
// What an index holds needs nothing of an app's schema. A document's fields
// are named by number, as a [search.Line] carries them: `f5` for the string at
// field 5, `m7` for the entries of the map at 7, each `{k, t}` -- one nested
// entry each, so that a key is a value to filter on and not a field, of which
// an app's labels would make thousands -- and `id` for the identifier's line.
// Dynamic templates map a field the first time a document has it. So a field
// renamed is the same field, a field added needs no new mapping, and an index
// is made again only when payday says the documents are of another shape
// ([search.ShapeOf]), or this adapter's mapping changed: a generation records
// the mapping it was made with, and one of another build's answers a shape
// that is not payday's, so the loop makes it again.
//
// Every text field is kept five ways (index.json): by nori's words (`f5`),
// whole (`.head`, the first 1024 UTF-16 units), as each pair of adjacent
// letters (`.gram`), as the starts of its words (`.prefix`), and as plain
// words for a letter mistyped (`.plain`). None of them folds again: the text
// is folded by payday ([search.Fold]), and the literal modes read it as it is.
//
// # Writes and versions
//
// See [Engine.Write]: every write reaches every generation the cluster lists
// as it begins, carries its version as an external one, and a removal is a
// document of its own, a tombstone, rather than a delete OpenSearch would
// forget a minute later.
//
// A call is bounded as a whole by its context, or by [Config.Timeout], no more
// than a minute, where its context sets none; a bulk write tells the cluster
// how long it may wait for a shard. A bulk a node has taken is applied whether
// or not anybody still waits for it, which no client can prevent: see
// [Engine.Write].
//
// # Writes a document cannot hold
//
// A row is refused, whole, with an error that names it and the limit, rather
// than indexed in part, which nobody would be told of: the loop puts it off
// and counts it as a row that fails by itself, `search status` shows a line
// put off, and the rows beside it are written. The document it had, if any,
// stays until it is written again. The limits are OpenSearch's:
//
//   - more than 10,000 map entries in one row, every map field together
//     (`index.mapping.nested_objects.limit`), which this adapter refuses before
//     it sends anything (see [maxEntries]);
//   - more map fields in one type's index than 50
//     (`index.mapping.nested_fields.limit`): each searched map is one nested
//     field, `m<n>`, so the first row with a 51st is refused by the cluster,
//     and so is every row with it after -- long before the next limit. What
//     an operator does is search fewer maps of the type;
//   - more fields in one type's index than 1,000
//     (`index.mapping.total_fields.limit`): six of every index's own, five for
//     each string field searched, seven for each map, and five more for a map
//     with an entry under the empty key, which is kept as a string, `f<n>`,
//     beside the entries -- 198 string fields, or fewer with maps. The first
//     row with a field past it is refused by the cluster, and so is every row
//     with that field after; what an operator does is search fewer fields of
//     the type;
//   - a map key longer than 32,766 bytes, which is kept whole to be filtered on
//     and is longer than Lucene keeps a term.
//
// # Searching
//
// See [Engine.Find]: every condition a filter and never a score, the
// unspecified mode's order made of constant scores, and no word expanded into
// some of the terms near it, chosen across the index -- so that neither what
// is answered nor its order says anything of documents the caller cannot
// read. The clauses one by one are on [textQueries].
//
// # A tenant taken out and put back
//
// [Engine.RemoveTenant] takes out every document of a tenant and every
// removal of its rows the index remembers, so that its rows put back are
// taken at the versions they carry. A removal remembers the tenant of what it
// replaced -- of a put earlier in the same write, or of what the index holds,
// read in real time -- and one written to an index that held nothing of its
// row has none, and stays: a removal that reached a fill's index before the
// fill wrote the row. If that row is put back at a version older than the
// removal, it is not found until it is written again or the index is made
// again. What stays is a type, an identifier and a version. After restoring a
// tenant, reindex.
//
// # The account
//
// The account a deployment signs in with needs, on the cluster, writing in
// bulk, and on the indexes under its prefix, everything:
//
//	PUT _plugins/_security/api/roles/app
//	{"cluster_permissions": ["indices:data/write/bulk"],
//	 "index_permissions": [{"index_patterns": ["app-*"], "allowed_actions": ["indices_all"]}]}
//
// Nothing is asked of the cluster's state: indexes are listed by asking for
// `app-*` itself, a removal's tenant by a GET of the document rather than
// `_mget`, and a tenant's documents taken out by a search and a bulk delete
// rather than `_delete_by_query` -- `_mget` and the scroll each of which the
// security plugin would count as a permission on the cluster; a GET is one on
// the index, which `indices_all` covers. Two deployments sharing a cluster
// have two prefixes, neither of which is the other's and a dash: `app-*`
// covers `app-eu-*`, which this adapter never touches but such a role would
// allow. The adapter cannot see another deployment's prefix; it refuses one
// of its own that ends in a dash, and the rest is the operator's.
//
// # When the cluster does not answer
//
// Every call answers an error: a search is Unavailable, and what a write
// changed waits in the queue (see `search.Indexer`). A node that does not
// answer is passed over for the next one in `addrs`. The cluster's error is
// answered as it is, and can hold what was asked -- a query's text -- which is
// why nothing here logs what a search or a write was answered. The one thing
// it says in the log ([Config.Log]) is indexes it meant to remove and could
// not -- their names, and why -- which the next `search status`, Begin or
// Swap removes.
package searchopensearch
