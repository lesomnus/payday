# Changes that keep the contract

`version.Contract` names what the Go code `pd gen` writes for a server relies
on in payday's runtime. A change to that -- to what the generator writes for
`internal/apptest`, to what `testdata/surface.txt` records of the runtime's
exported API (a line gone; an added one is not asked about), or to the version
of a protobuf-orm module payday requires -- either raises the number or is
entered here, newest first, as a second-level heading saying what changed and
a paragraph saying why code generated before it runs on this runtime as it
did. `cmd/contractguard` refuses it in CI otherwise.

"Runs as it did" is about the one direction a binary has. It links one payday,
the newest any of its modules asks for, so the question is always whether code
an earlier payday generated runs on a later runtime -- never the other way
round. It does when:

- the runtime gains something: earlier generated code does not use it;
- the generator writes something different that the runtime does not rely on:
  a comment, an order, a new feature only code that declares it uses;
- a protobuf-orm module moves, and code its earlier generator wrote runs on its
  later runtime unchanged -- which that module's own change says, and the
  entry points at.

It does not, and the number is raised instead, when the runtime takes away or
changes the meaning of something earlier generated code uses or hands it; when
the runtime comes to rely on something only the new generator writes; and when
the generator fixes something earlier generated code must not go on running
without -- a wall, a lock, a check. Raised, it refuses every app's server until
that app generates again, and an app that runs another app's server in its
process upgrades that app first.

CI's `contract` job asks it two ways, against the main before the change:

1. **The shape** (`cmd/contractguard -regen`): what this generator writes for
   the reference app's schema as that main had it, the lines of
   `testdata/surface.txt` gone, and protobuf-orm's versions in `go.mod`.
2. **The reference app as that main had it** -- its generated code and its
   tests -- run on this runtime, unless the number is raised. A test of it
   that fails for a reason generated code does not meet -- it asserts words
   this change rewords, say -- is named in the entry on a line of its own,
   `skip: TestName`, and left out of that run.

An entry is reviewed with the change. Nothing checks that what it says is true.

## The contract is 1

Where it starts (payday#475). Before it, `Check` held generated code to the
payday that wrote it, commit for commit.
