# Contributing

**Bug reports and feature requests are welcome. Code is not.**

Pull requests are restricted to collaborators, so there is no way to send one
by accident. Please do not paste a patch into an issue either, and do not
describe a fix in code.

## Why

I want this project to remain something I can design and maintain end to end.
Accepting outside code means accepting the design decisions that came with it
and the maintenance that follows, and that is not what I want for this one.

It is not a judgement about anyone's code, and it is written down because a
policy nobody states is one people run into.

Nothing about that restricts what you may do with what is here. It is Apache
2.0, and a release made under those terms stays available under them.

## What is useful

**Describe the problem, not the fix.** Open an issue with:

- what you did, what you expected, and what happened
- the smallest schema or request that shows it
- versions — this module, Go, and the database if one is involved

A good report is worth more than a patch, and it is the harder half to come by.
If you have worked out why something breaks, say why in prose -- that is an
explanation rather than a patch, and explanations are welcome.

## Security

Report privately rather than in an issue: use GitHub's security advisory form on
this repository, or email the address on the commits.

Before reporting that the tenant wall or a relationship engine tells a caller
something about a row it may not read, read what each is written down to tell
anyway: [what the wall tells anyway](docs/guide/permissions.md#what-the-wall-tells-anyway-a-key-or-a-name-that-is-taken)
(an `Add` with an identifier or a table-wide unique value another tenant holds
is `AlreadyExists`, by design) and
[what relations do not cover](docs/guide/relationships.md#what-relations-do-not-cover).
Something on those lists is a decision, not a finding.
