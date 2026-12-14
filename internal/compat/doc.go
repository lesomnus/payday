// Package compat holds what payday keeps for code another payday generated.
//
// Its tests each hold one part of a rule `docs/migrating.md` states where `buf
// breaking` alone does not: payday's own schema, for a client another app
// generated. Its code is the contract guard's (`cmd/contractguard`): what code
// `pd gen` writes for a server relies on in the runtime, and whether a change
// to that raised `version.Contract` or said in compatible.md why not.
package compat
