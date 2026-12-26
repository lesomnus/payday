# What the operator keeps about a tenant

Some of what an app knows about a tenant is not the tenant's to change: its
plan, its contract, how long its history is kept, a quota, a legal hold. The
tenant should be able to **read** it — a settings page that says *your plan
keeps two years of history* — and only the deployment's operator should be able
to **write** it.

This page is where to put that, and how the trail's retention reads it.

- [1. An entity of its own](#1-an-entity-of-its-own)
- [2. Who reads it, and who writes it](#2-who-reads-it-and-who-writes-it)
- [3. The trail asks it](#3-the-trail-asks-it)
- [4. When a window shortens](#4-when-a-window-shortens)
- [5. A hold, and a tenant leaving](#5-a-hold-and-a-tenant-leaving)
- [6. Showing that the archive is what it was](#6-showing-that-the-archive-is-what-it-was)
- [7. A tenant's trail that leaves with it](#7-a-tenants-trail-that-leaves-with-it)
- [8. A tenant in a search engine's index](#8-a-tenant-in-a-search-engines-index)

And one thing the operator meets about the whole database:

- [9. Which payday a database was written by](#9-which-payday-a-database-was-written-by)

Running the server itself is in the server guide:
[configuration](server.md#5-configuration),
[the database and its migrations](server.md#7-the-database),
[logging an error](server.md#10-logging-an-error) and
[stopping](server.md#11-stopping).

## 1. An entity of its own

Declare an entity for it, tenanted, with a row per tenant:

```sh
go tool pd entity add --tenanted Contract .
```

```proto
message Contract {
  // ...what `pd entity add` wrote: the key, the tenant, the timestamps.

  // How many days this tenant's history exists at all.
  uint32 history_days = 8;

  // From when, so that a change can be dated rather than applied on save.
  google.protobuf.Timestamp date_effective = 9;
}
```

Not fields on `Tenant`, for two reasons.

**A tenant can write its own row.** Its name, its alias and its labels are its
own to change, so an operator's field beside them turns the rule into a check
on *which fields this patch touches* — on every path that patches a tenant.
A path that forgets is a tenant extending its own
contract. An entity of its own makes the rule one about **an RPC**, which is a
line in your policy and nothing else.

**A contract has a time dimension.** A plan changes on the first of the month,
a downgrade has a grace period, a regulated customer's obligation ends on a
date. A field on `Tenant` holds what is true now and the trail holds what it
used to be; an entity can hold the rows that say from when, which is what the
questions above ask.

And it grows without touching anything else: a quota, a hold, a feature that
only some plans have is a field here, or an entity beside it.

## 2. Who reads it, and who writes it

`--tenanted` puts it behind the wall, so a tenant's caller reads its own
contract and nobody else's — the same rule as everything else of theirs, with
nothing written for it.

What the wall does not decide is **who may call what**. That is your
`gate.Policy` — see [what a caller may see](permissions.md#5-what-a-caller-may-see)
— and the rule is two lines of it:

- the tenant's roles may call `ContractService/Get` and `List`;
- **no** tenant role may call `Add`, `Patch` or `Erase`.

The writes go through the operator's path: a command at a shell on the
ungated server, or a console whose callers are the deployment's own operators.
Not a flag on a tenant's caller — see
[the two servers](server.md#2-the-two-servers-and-why-there-are-two) for why
there is no such thing as an operator inside a tenant.

`Add` is worth a second look. It has no row to narrow, so the wall says nothing
about it; whether a tenant may create its own contract is decided by the policy
alone.

## 3. The trail asks it

The trail's retention is per kind of thing, and per tenant when the app answers
for them: `trail.Policy.Tenants` is asked once a pass about each tenant — see
[the runtime](../runtime.md#and-per-tenant-when-the-app-answers-for-them).
Through ent, because the sweep is the deployment acting on itself and not a
caller:

```go
p, err := c.Audit.Policy()
if err != nil {
	return nil, err
}

p.Tenants = func(ctx context.Context, tenant pdid.Id) (trail.Tenant, error) {
	v, err := db.Contract.Query().
		Where(contract.TenantIdEQ(tenant.Uuid())).
		Only(ctx)
	if ent.IsNotFound(err) {
		// No contract: the deployment's own windows.
		return trail.Tenant{}, nil
	}
	if err != nil {
		// Keeps everything of theirs this pass, and says so in the log.
		return trail.Tenant{}, err
	}

	return trail.Tenant{Keep: &trail.Keep{
		Retain:  90 * 24 * time.Hour,
		Destroy: time.Duration(v.HistoryDays) * 24 * time.Hour,
	}}, nil
}
```

Three things the answer can rely on:

- **The zero answer is the deployment's.** A tenant with no contract keeps what
  `audit:` says.
- **An error keeps everything.** Nothing of that tenant's is moved or destroyed
  until the next pass that gets an answer — not the deployment's window, which
  nobody chose for them.
- **The deployment's floors still hold.** `audit.min` is what the deployment
  owes whatever a contract says, and an answer below it is raised to it.

A tenant that has left still has a trail, so the callback is asked about
tenants that no longer exist. What it answers is what your offboarding says:
the deployment's windows, or a short one once its grace is over.

### And the past's window, from the same row

An app that keeps a past (`option (payday.app) = {past: ...}`) lets it go by a
window too, asked of it per tenant as the trail's is: `past.Expirer.Window`, or
the `past.Window` it hands `past.Expire` itself. **Answer both from one
source**, the same row. The trail keeps the writes that made the past, so two
answers are a trail that outlives the history it records -- holding as values
what the past let go -- or a past whose making the trail has already
forgotten. And a hold has to hold both: a legal claim on a tenant's history is
on the history and on its record.

```go
// window is how long this tenant keeps its history, and its holds, as of now:
// the one answer both the trail and the past are given.
func window(ctx context.Context, db *ent.Client, tenant pdid.Id) (time.Duration, []string, error) {
	v, err := db.Contract.Query().Where(contract.TenantIdEQ(tenant.Uuid())).Only(ctx)
	if ent.IsNotFound(err) {
		return 0, nil, nil // forever, and no hold
	}
	if err != nil {
		return 0, nil, err
	}

	var holds []string
	if v.HoldReason != "" {
		holds = []string{v.HoldReason}
	}
	return time.Duration(v.HistoryDays) * 24 * time.Hour, holds, nil
}

p.Tenants = func(ctx context.Context, tenant pdid.Id) (trail.Tenant, error) {
	keep, holds, err := window(ctx, db, tenant)
	if err != nil {
		return trail.Tenant{}, err
	}

	t := trail.Tenant{}
	if keep > 0 {
		t.Keep = &trail.Keep{Retain: 90 * 24 * time.Hour, Destroy: keep}
	}
	if len(holds) > 0 {
		t.Hold = &trail.Hold{Why: strings.Join(holds, "; ")}
	}
	return t, nil
}

expirer := past.Expirer{
	Tenants: pd.PastTenants(db),
	Window: func(ctx context.Context, tenant pdid.Id) (past.Window, error) {
		keep, holds, err := window(ctx, db, tenant)
		return past.Window{Keep: keep, Holds: holds}, err
	},
	In: pd.PastIn(ungated, drv, content),
}
```

Both read an error the same way -- nothing of the tenant's goes that pass -- and
both apply a window from the next pass that reads it, so a grace is the
callback's to answer for either, as below. If the app keeps history of its own
beside the past -- time rows, documents -- have that read the same row as
well, so that nothing disagrees about how long this tenant's history lasts.

## 4. When a window shortens

The trail applies whatever the callback answers from the next pass, so **grace
is the callback's**: a contract whose new window takes effect after a grace
period answers with the old one until it has run out. `date_effective` is what
makes that a lookup rather than a calculation somebody repeats.

Before the change takes effect, `trail.Policy.Preview` says what an answer would
take, kind by kind — rows that would leave the database, rows that would stop
existing — without changing anything:

```go
got, err := p.Preview(ctx, pd.TrailStore(db), tenant, trail.Tenant{Keep: &next})
// got["robot"].Discarded rows of robots would stop existing on the next pass.
```

Which is the warning a downgrade should come with, and the number a dashboard
shows after.

What a tenant may **view** and what is **kept** are two different things, and
they can shrink at different times: a downgraded plan can stop showing history
at once, from your read path, while the trail keeps it until the grace is over
— so a plan that comes back shows it again.

## 5. A hold, and a tenant leaving

A legal hold is the operator's too, and it goes in the same entity: a field
saying it is on and why, which the callback answers as `Hold`.

```go
out := trail.Tenant{Keep: &trail.Keep{...}}
if v.HoldReason != "" {
	out.Hold = &trail.Hold{Why: v.HoldReason}
}

return out, nil
```

While it is on, nothing of the tenant's trail stops existing: a pass still
moves its rows into the archive, and destroys nothing. A person asking to be
erased gets back what a hold kept — `trail.Forgotten.Held` — and is erased
again when it lifts, which is the app's to remember. See
[the runtime](../runtime.md#legal-holds).

A tenant leaving is `trail.Policy.PurgeTenant`, called **when** the app decides:
at once, or once the grace an offboarding gives has run out. A contract row
that says when it ends is what makes that a lookup.

```go
plan, err := policy.PlanTenantPurge(ctx, pd.TrailStore(db), tenant)
// The confirmation an operator reads: plan.Removed rows go, plan.Blanked keep
// their events, plan.Chunks of the archive are erased.

got, err := policy.PurgeTenant(ctx, pd.TrailStore(db), tenant)
```

It refuses while a hold is on, and answers what another tenant's hold kept of
the rows the two of them share.

That is its trail. Its rows are the app's to remove, and `pd.Tables` is which
tables they are in: every table of the schema, payday's own among them, in the
order rows can be deleted in. `pd gen` writes it, so a table payday or you add is
in it without a list of yours to keep.

```go
for _, t := range pd.Tables { // slices.Backward(pd.Tables) to write them back
	switch t.Of {
	case tables.OfTenant:
		// Remove the tenant's rows of t.Name, and put them on the trail with
		// pd.RecordErased. The last of these is the tenant's own table.
	case tables.Global: // no tenant's
	case tables.OfPayday: // payday's own records: PurgeTenant takes what is the tenant's
	}
}
```

The outbox is among payday's own, though its rows have a `tenant_id`: deleting a
tenant's rows of `outbox` is not supported, since one deleted before it is published
is a change a subscriber may never be told of. Leave them to the loop that drains it, which
deletes each once it is published.

payday lists them and does not remove them. How a row says its tenant, by a column
or by a path of edges, is what your schema declared; a table you made beside the
schema is not in the list; and what you keep is your contract's to say
([limits](../limits.md#tenancy-and-authorization)).

Or the tenant **retires**, `trail.Policy.RetireTenant`, which does to its trail
what `PurgeTenant` does, but for what
the deployment's floors are on: `audit.min` and `audit.by.<kind>.min` are what
the deployment owes whoever it answers to — the access record PIPA has a
processor keep for a year — and a purge takes that with the tenant. A
retirement leaves those rows, and the tenant's key, for as long as each floor
has to run, and the passes destroy them as it does; once the last has passed,
a pass purges what is left. Everything else goes at once, as a purge's does.

Which of the two is the contract's to say, or the law the tenant is under: a
field on the same entity, read where the app offboards.

```go
leave := policy.PurgeTenant
plan := policy.PlanTenantPurge
if v.KeepFloors {
	leave, plan = policy.RetireTenant, policy.PlanTenantRetire
}

ahead, err := plan(ctx, pd.TrailStore(db), tenant)
// ahead.Kept is what stays, by kind, and ahead.Until when the last of it goes.

got, err := leave(ctx, pd.TrailStore(db), tenant)
```

A retirement is recorded in the archive, so it needs one; with floors and no
archive it is refused. The callback goes on being asked about a retired tenant
for its hold — answer one without an error once its contract is gone — and
its windows are not asked: it keeps what its floors are on, and nothing else.

A tenant put back under the identifier it had — restored from its export into
the deployment it retired from — is still the tenant that left to every pass,
until it is taken back. Do that before writing anything of it:

```go
back, err := policy.Return(ctx, pd.TrailStore(db), tenant)
// back.Records is how many records of its retirement were lifted, and
// back.Retired when it had retired; a purged tenant needs nothing taken back.
```

`policy.Retired` answers which tenants have retired, with when each did and
until when its floors keep what they keep (`Retirement.Until`).

Nothing holds what a retired tenant left past its floors, so a demand to
preserve it is answered by taking it out while it is there, for keeping apart
from the deployment — and the same works for a live tenant:

```go
out, err := policy.ExportTenant(ctx, pd.TrailStore(db), tenant, trail.Export{
	By:  who,                  // the operator, as your command knows them
	Why: why,                  // the request it answers
	To:  []age.Recipient{key}, // whoever keeps it: written encrypted to them, and never otherwise
}, w)
// out.Digest is the manifest's, which the act's receipt names.

got, err := trail.OpenTenantExport(r, []age.Identity{id}, trusted, nil)
// trusted is the deployment's public keys, as audit.checkpoints.trust lists
// them: every file is what the manifest says, and the manifest is theirs
```

Record it as a download of people's data, with its reason, as you record any.
Sealed rows are opened as the bundle is written, so the command needs the
master's private half (`audit.keys.identity`).

## 6. Showing that the archive is what it was

The commands for this are payday's, `pdcmd/trailcmd`, and `pd new` mounts them
as `trail` (`cli/trail.go`):

| | |
| --- | --- |
| `trail verify` | the archive against the account the database keeps of it; `--full` reads every blob |
| `trail accept` | what `verify` found, accepted as it is |
| `trail rows` | the live rows against the digests the trail keeps of them; `--accept` accepts what that found |
| `trail owed` | the erasures not done yet, and whose hold keeps them |

```sh
acme trail verify --full
acme trail accept --of sha256:… --full --by somebody --why 'the disk lost it; restored from Tuesday'
```

Run `verify` and `rows` on a schedule, and have it page somebody when one
fails. A check that found something fails with an error whose `ExitCode()` is 3,
which is what a `main` that asks [`pdcmd.ExitCode`](commands.md#9-what-a-command-exits-with)
exits with; any other error is a check that did not run, which is worth a page
as well. What the trail logs as a warning while a command runs
is on stderr. The text is for a person and its wording changes; a script reads
`-o json`.

An app `pd new` did not write mounts them by what its trail is:

```go
trailcmd.New(trailcmd.Options{
	Open: func(ctx context.Context) (*trailcmd.Deployment, error) {
		s, err := cmd.Build(ctx, *c) // what `serve` builds, and serves nothing here
		// ...
		return &trailcmd.Deployment{
			Store:  pd.TrailStore(s.Ent),
			Policy: s.Trail, // the one `serve` sweeps by, with its lease and its tenants
			Rows: func(ctx context.Context) (audit.Rows, error) {
				return pd.Digests(ctx, s.Ent, s.Contents.Digest, s.Trail)
			},
			Record: func(ctx context.Context, action string, ids []pdid.Id) (int, error) {
				return pd.Record(ctx, s.Ent, s.Contents, action, ids)
			},
			RecordErased: func(ctx context.Context, action string, ids []pdid.Id) (int, error) {
				return pd.RecordErased(ctx, s.Ent, s.Contents, action, ids)
			},
			Close: s.Close,
		}, nil
	},
})
```

What stays the app's:

- **Who accepts.** `--by` is believed as it is typed. An app that knows its
  operators hands over `Options.Who`, and there is no `--by`. The lines that
  `rows --accept` writes say who in their reason and name no actor; to name one,
  frame the context in `Record` and `RecordErased`.
- **Who may run them.** They open the database and the archive with the
  deployment's own configuration, so it is whoever may read that. To put them
  behind an operator's RPC, call what they call -- `Policy.Verify`,
  `Policy.Accept`, `Policy.Owing` and `trailcmd.AcceptRows` -- and print on the
  other side.
- **Every other act on the trail**: reading it, pruning, purging and exporting.

`trail accept` takes the trail's turn on the deployment's lease, as a pass does.
With `spin.lease: local` or `none` that reaches no other process, so stop the
serving process first, or name a lease that does.

The rest of this section is what the commands do, for reading what they print
and for calling it yourself.

What a customer or an auditor asks of an archive after *was it deleted* is *has
it changed*. The database keeps an account of every blob of the archive, and
`trail.Policy.Verify` answers the second question:

```go
v, err := policy.Verify(ctx, pd.TrailStore(db), full)
// v.Findings: a chunk missing, one nobody wrote, bytes that are not their
// digest, a checkpoint the manifest no longer adds up to. Empty is the
// archive as the database says it is. v.Digest is the findings as one
// digest, and v.Accepted the latest acceptances.
```

Keep checkpoints apart from the archive, on a store that refuses deletion —
`audit.checkpoints.dir` — so that somebody who can write the database and the
archive both cannot rewrite what the archive held. They are signed with
`audit.checkpoints.key`, and an archive is refused without one: a key mounted as
a secret, to start with, which `openssl genpkey -algorithm ed25519` or
`trail.GenerateKey` makes; a key the process cannot give away — a TPM, an HSM,
Vault, a cloud KMS — is named there by its URI once the app imports what speaks
to it (see [keys in a device](../runtime.md#keys-in-a-device)), and any other
`crypto.Signer` is handed in as `trail.Policy.Signer`. A key that is changed
keeps the one before it in `audit.checkpoints.trust` until the next has signed
a checkpoint and the rows the one before signed are accepted again; left out
sooner, what it signed is a history no trusted key signed, which an operator
accepts once (`Policy.Accept`, below).

The live rows can be checked as well. With `audit.digest.key`, each row of the
trail keeps a keyed digest of the row its write left. The key is a file of
`openssl rand -base64 32`, mounted as a secret, as the checkpoint key is. The
generated `pd.Digests`, handed the policy so that it reads the archive too,
finds a row somebody changed in the database past the servers, one somebody
added there and one somebody removed. `trail rows` runs it, prints the kinds it
skipped, and the findings as one digest, `audit.Rows.Digest`.

`trail rows --accept` takes that digest back and accepts what an operator has
looked at -- rows a migration rewrote, rows written before the trail could say
anything about them, rows of a kind written before it declared a field personal
(`audit.Rows.Unsealed`, which are listed and no finding). It checks again, is
refused when that answers another digest, and then puts a line on the trail for
each row, as the act `payday.trail.rows.accept` with who and why as its reason:
`pd.Record`, which seals each as it is, or `pd.RecordErased` for ones that are
gone. A row whose line keeps a digest not its own (`forged`), or one under a key
not held (`key-not-held`), is not accepted, and neither is anything beside it:
look at the line, or give the key. See
[a digest of the row the write left](../runtime.md#a-digest-of-the-row-the-write-left).

A deployment that was given its digest key after its first write says when, in
`audit.digest.since`, and a key it lets go goes into `audit.digest.retired` by
its fingerprint (`audit.FingerprintOf`) rather than out of the configuration:
otherwise every row is a finding, which is what a check with the wrong key is.

The key signs every row of the manifest as well, so that a row changed after
the latest checkpoint is found too, and each checkpoint names the one before
it. On a WORM mount, say so — `audit.checkpoints.write_once: true` — and the
process never erases or relabels a checkpoint either; on S3 with Object Lock,
hand the store in as `trail.WriteOnce(store)`. Rows signed by a key the
deployment no longer trusts are findings until an operator accepts them once,
which signs them as they stand.

Name witnesses for the checkpoints too, `audit.checkpoints.witnesses`: what
hears each checkpoint outside the database and the archive, so that a chain cut
short at its newest is found ([witnesses](../runtime.md#witnesses)). `pd new`
links payday's two in `cli`; another app imports `config/witnesslog` and
`config/witnessstore`. `log:` tells the log and a gauge, and is a witness only
with the alerts the runtime docs give set on it; `store:<dir>` keeps what it
hears on a disk of its own — mount it with credentials neither the database's
nor the archive's, and on a disk that refuses deletion. `rekor:` logs each
checkpoint's digest to a transparency log (`config/witnessrekor`,
[experimental](../migrating.md#what-is-experimental)): a log of
your own, or public Sigstore only by choice, after the runtime docs' part on
it — and with a monitor of the log set to the deployment's key, which is what
watches the head there. A verification lists what each heard last
(`Verified.Heard`).

Every act that changes the archive ends in a checkpoint, as a pass does. Once
the rows no longer add up to the latest one, none is taken — every act says so
in its error, after doing what it does — until an operator who has looked
accepts.

An acceptance is of what the operator looked at, by the digest the
verification printed, and says who and why. `trail accept` is:

```go
v, err := policy.Accept(ctx, pd.TrailStore(db), trail.Acceptance{
	Of:  digest, // what `verify` printed, as the operator gives it back
	By:  who,    // the operator, as your command knows them
	Why: why,
})
```

It verifies again and is refused (`trail.ErrUnreviewed`) when that finds
anything else. Where you call it yourself, take the digest from the operator,
and never from a verification of your own. The
acceptance ends in a signed checkpoint that keeps who, why, the digest and what
was accepted, and in a receipt (`accept`). A database restored from a backup
older than the latest checkpoint is accepted only as that: `--restored` names
the checkpoint the backup holds (`Acceptance.Restored`), and the operator looks
first at what `Verify` lists as `lost` — what the newest checkpoint says
the archive held, and it no longer does.

An export of a tenant's trail — a tenant leaving, a person asking what is kept
about them — reads the archive the same way:

```go
err := policy.ReadTenant(ctx, pd.TrailStore(db), tenant, pd.TrailOf(func(v *app.Audit) error {
	// only what the manifest accounts for; a chunk whose bytes changed is an error
}))
```

`trail.ReadTenant` reads the archive as it is, for when there is no database
left to check it against. See [the runtime](../runtime.md#the-manifest).

## 7. A tenant's trail that leaves with it

A tenant that leaves is purged from the archive, and not from the archive's
backups, which are kept as long as the archive is. Sealing what the rows say
with a key per tenant is how it leaves those too. It is
[experimental](../migrating.md#what-is-experimental), and may change or go away in
a minor release:

```sh
age-keygen -o master.txt    # kept offline; its public half is printed
```

```yaml
audit:
  archive: /var/lib/acme/audit
  keys:
    dir: /var/lib/acme/audit-keys   # a store of its own, not inside the archive
    master: age1…                   # the public half of master.txt
```

The serving process seals and never reads: it holds the master's public half
and the tenants' public halves, and nothing that opens a row. A command that
reads what the rows say — an export, a subject access request — is given the
master for that run alone, by its file or the key itself:

```sh
ACME_AUDIT_KEYS_IDENTITY=/run/secrets/master.txt acme tenant export --tenant @acme
```

Without it, `policy.ReadTenant` refuses a sealed row with `trail.ErrSealed`,
rather than handing over a row with its contents missing.

`policy.PurgeTenant` destroys the tenant's key before anything else, so a purge
that stops part way has already made what was the tenant's alone unreadable,
and asking again finishes the rows. Back the key store up on a **short**
schedule and keep few copies: how long a departed tenant's rows can still be
read from a backup is how long the key store's backups are kept. And never on
a store that keeps what is erased -- a versioned or Object-Locked bucket keeps
every key it was ever given, and a purge then destroys nothing. See [the
runtime](../runtime.md#sealed-contents).

## 8. A tenant in a search engine's index

A deployment that names a search engine keeps a copy of what its searched rows
hold in the engine's index, personal fields included, and a tenant that leaves
has to leave it too. The index is made from the rows, so it is not backed up and
nothing in it outlives them for long; what keeps it is the loop
`payday.search.index`, one process of the deployment under the lease
([the search guide](search.md#13-the-engine-and-the-index-it-keeps)).

- **A tenant taken out whole**, beneath the servers, says so in the same
  transaction: `pd.SearchTenantErased(ctx, tx.Client(), s.Contents, tenant)`.
  The loop then removes every document of it in one call, if the engine can,
  from every index it has -- one being filled too -- and once more five
  minutes later on the database's clock (`Indexer.Grace`), after any reindex
  running then has ended,
  so that nothing a reindex read before the tenant went brings it back. An
  engine that cannot, but can make its index again, makes it again once those
  five minutes have passed: one reindex for every tenant taken out up to a
  minute before it began. One that can do neither puts the line off a minute
  at a time, and the log says so as an error each time, until you remove the
  tenant's documents with the engine's own tools and delete the line from the
  queue's table (`searchstale`, `kind` 2, `object_id` the tenant): its
  documents, personal fields included, stay in the engine until then. A search
  shows none of them either way: each candidate is read back from the rows,
  which are gone.
- **A tenant put back** from its export says `pd.SearchTenantRestored` in the
  transaction that writes its rows, and the loop writes every row of it again
  -- and again after a removal of the same tenant still to come, so the tenant
  ends put back.
- **While the engine does not answer**, writes go on and wait in the queue,
  and a search that asks it is `Unavailable`. The log says
  `search: the index is not kept current; what changed waits in the queue` as
  it begins, `... still not kept current ...` once a minute, and
  `search: the index is kept current again` when the engine takes a write
  again, and nothing in between. Nothing is counted against a row for the
  outage, so the queue drains within about a minute of the engine coming back,
  however long it was down. A row the engine refuses by itself, alone in a
  quiet queue, reads the same way until something else is written beside it.
- **How soon.** A write is in the index within about a second of its commit
  -- before its call answers, for what a call wrote -- unless the engine is
  down, the queue is more than a batch behind, or its line is put off (below).
- **How far behind** the index is, is what the queue holds:
  `Indexer.Behind(ctx)`, for a status page or a command of the app's -- the
  lines due and the age of the oldest; the lines put off for failing, the
  oldest and the most times one was; the removals waiting their second write
  (and, for seconds, puts held after a pass the engine took nothing of); those
  waiting on a fill; and when a server with no engine last said it runs. Every
  process reads the same, on the database's clock. `search: the index is behind the database` is in the log once a minute
  while the oldest line due is more than a minute old. Each removal's line
  stays five minutes, for its second write, so a queue is rarely empty after
  an erase.
- **Lines put off.** A row whose document cannot be made or that the engine
  refuses by itself -- while it takes another write in the same pass -- is
  put off by a wait of its own, from two seconds to five minutes, and does not
  hold up the rest; so is a newer build's line during a
  deploy, a minute at a time, and one the engine cannot do. The log says so
  once a minute while any is -- `search: lines are put off in the queue` --
  with how many and the oldest's kind, type and count: a warning, and an
  error once the oldest was written more than ten minutes ago. A newer build's
  line is done when that build runs; a row refused for good is fixed by
  fixing the row; the rest are yours to act on.
- **A deployment that runs without its engine** -- `search.engine` taken out
  of the configuration, or some replicas during a rolling deploy -- writes no
  lines, so the index misses what changes, a person forgotten included. Each
  server that runs with no engine keeps one line saying so, once a minute, at
  the database's time -- so no server's clock running behind or ahead changes
  how old the loop finds it. A loop with the engine that finds it kept within
  three minutes leaves it, says
  at ERROR once a minute `search: a replica is running with no search engine
  named; what it writes is not indexed`, and searches answer from the index as
  it is; once no such server has kept it for three minutes, it makes the index
  again and takes the line out. Writes made by a command of the app's with no
  server running are covered only by a line a server left; if a deployment was
  only ever written to by commands and has an index, run `search reindex` when
  you name the engine.
- **Making the index again.** The loop makes it by itself as it starts, and
  looks again every minute, when the engine has none -- one removed under it
  too -- or one of another shape -- a build that searches a field more, or
  finds a type's tenant another way -- or the deployment ran without its
  engine (above); a search answers from the old index until the new one is
  swapped in, or `Unavailable` with none. While a new index is beside the one
  that answers, each removal's second write waits, a minute at a time at most,
  and new writes are indexed all the same. One left by a reindex that stopped
  part way -- a process that died while filling -- is said in the log once a
  minute, and after ten minutes at ERROR: `search: another index has been
  beside the one that answers for minutes, and this process is not filling
  it`. Check that no reindex is running in any process -- a command of yours,
  a replica starting -- and run `search reindex`, whose start removes what the
  stopped one left; `search status` shows how many removals wait on it. The
  loop does not do it for you: it cannot see whether another process is
  filling. An operator asks for one with `Indexer.Reindex(ctx)`, which
  returns once the new index is swapped in, with the documents of each type it
  wrote; it takes turns with the loop's own on the deployment's lease. An
  engine that cannot make its index again refuses it
  (`search.ErrUnsupported`), and the loop keeps the index it has.
- **How it stands**: `Indexer.Status(ctx)` -- each type's rows in the
  database and documents in the index, the shape of the index and of this
  build, the queue as above, and whether a reindex is running. A type with
  more documents than rows holds a document of something gone -- a write that
  was on its way for longer than five minutes -- which a search shows nothing
  of and a reindex clears.
- **Taking search out**: `Indexer.RemoveIndexes(ctx)` removes every index the
  deployment made in its engine, after which the deployment names none.

These are functions, and the commands are the app's: the test app mounts
`search reindex`, `search status` and `search remove --yes`, each building the
server from the deployment's configuration and calling one of them
(`internal/apptest/cli/search.go`). See
[the search guide](search.md#14-saved-then-searched-and-the-index-made-again).

## 9. Which payday a database was written by

A database says of itself whose it is and which payday last migrated it, in one
row:

```sql
SELECT app, format, payday, date_migrated, date_created FROM storemark;
```

`format` is the number of what payday stores, and goes up only when payday
changes that in a way the tables do not show. `payday` is a version, or
`(devel)` for a build that links a payday it cannot name. On SQLite the times
are nanoseconds since the epoch. The app's migration writes the row
([the server guide](server.md#which-payday-the-store-was-migrated-by)), and no
one else needs to: `<app> migrate` in what `pd new` writes, or `serve` with
`db.migrate: true`.

A process refuses to start, with one of these, and changes nothing:

| It says | When | What to do |
| --- | --- | --- |
| `a newer payday wrote this store: its format is 2, last migrated by payday v0.3.0, and this build (payday v0.2.0) knows none past 1` | serving, and migrating | this is an older build than the one that last migrated: roll forward, or restore the backup from before that migration. There is no way back from a format |
| `this store is another app's: it says it is "roster"'s, and this app is "fleet"` | serving, and migrating | `db.dsn` names the wrong database |
| `this store is not migrated to this build's payday: its format is 1, and this build's (payday v0.3.0) is 2` | serving with `db.migrate` off | `<app> migrate`, then serve |
| `this store is not migrated to this build's payday: nothing in it says which payday wrote it` | serving with `db.migrate` off | the same: a database that is new, or that was last migrated before payday wrote the row, or by a tool that is not the app |

So where the format goes up, a rolling deploy does not roll back past the
migration: the old build goes on serving where it is already running, since the
row is read as a process starts, and does not start again. Between two builds of
one format, either starts.
