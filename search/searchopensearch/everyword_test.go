package searchopensearch_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/search"
	"github.com/lesomnus/payday/search/searchopensearch"
)

// What the unspecified mode finds with [searchopensearch.Config.EveryWord]
// and without it. nori makes pieces of one typed word, and without it a value
// holding one piece is found, last; with it, never.

// pieces is a tenant's rows each of whose values shares a piece of a word
// with another's, written to an engine with `opts`.
type pieces struct {
	e                      *searchopensearch.Engine
	code, server, kb1, kb2 pdid.Id
	devTeam, platformTeam  pdid.Id
}

func piecesOf(t *testing.T, opts ...func(*searchopensearch.Config)) pieces {
	t.Helper()
	p := pieces{e: made(t, deployment(t, "pieces", opts...), "s")}
	tn := pdid.New(tenantDomain)
	for _, v := range []*pdid.Id{&p.code, &p.server, &p.kb1, &p.kb2, &p.devTeam, &p.platformTeam} {
		*v = pdid.New(robotDomain)
	}
	require.NoError(t, p.e.Write(t.Context(), []search.Op{
		search.Put(doc(p.code, tn, at(1), name("E2E-ABC12"))),
		search.Put(doc(p.server, tn, at(1), name("웹 서버 2"))),
		search.Put(doc(p.kb1, tn, at(1), serial("KB-1"))),
		search.Put(doc(p.kb2, tn, at(1), serial("KB-2"))),
		search.Put(doc(p.devTeam, tn, at(1), name("개발팀"))),
		search.Put(doc(p.platformTeam, tn, at(1), name("플랫폼팀"))),
	}))
	return p
}

// TestEveryWordFindsNoRowByOnePieceOfAWord: a code typed whole finds the row
// it is the value of, and not one holding a piece of it -- `e2e-abc12` is
// `e`, `2`, `e`, `abc` and `12`, and `웹 서버 2` holds `2`; `kb-1` finds
// `KB-1` and not `KB-2`, which holds `kb`; and a compound finds no other
// compound that shares one of its words, `팀`.
func TestEveryWordFindsNoRowByOnePieceOfAWord(t *testing.T) {
	x := require.New(t)
	p := piecesOf(t, findingByEveryWord)
	x.Equal([]pdid.Id{p.code}, find(t, p.e, "e2e-abc12"))
	x.Equal([]pdid.Id{p.kb1}, find(t, p.e, "kb-1"))
	x.Equal([]pdid.Id{p.devTeam}, find(t, p.e, "개발팀"))
}

// TestWithoutEveryWordOnePieceOfAWordFinds: the same queries, the tier left
// in, find the row of the whole value first and the rows holding a piece of
// it after -- `e2e-abc12` the name `웹 서버 2` and then the serial `KB-2`,
// whose `2` is a piece of it too, a name weighing more -- which is what a
// ranked handful to pick from is answered.
func TestWithoutEveryWordOnePieceOfAWordFinds(t *testing.T) {
	x := require.New(t)
	p := piecesOf(t)
	x.Equal([]pdid.Id{p.code, p.server, p.kb2}, find(t, p.e, "e2e-abc12"))
	x.Equal([]pdid.Id{p.kb1, p.kb2}, find(t, p.e, "kb-1"))
	x.Equal([]pdid.Id{p.devTeam, p.platformTeam}, find(t, p.e, "개발팀"))
}

// TestEveryWordFindsWhatEveryOtherTierFinds: with the option, a value is still
// found by a word with a particle, a compound by its last word, a letter
// wrong, its start, a word begun, a fragment, and both words of two in
// another order.
func TestEveryWordFindsWhatEveryOtherTierFinds(t *testing.T) {
	x := require.New(t)
	e := made(t, deployment(t, "every", findingByEveryWord), "s")
	tn := pdid.New(tenantDomain)
	chair, server, monitor, garden, rack := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(robotDomain)
	x.NoError(e.Write(t.Context(), []search.Op{
		search.Put(doc(chair, tn, at(1), name("회의실의자"))),
		search.Put(doc(server, tn, at(1), name("웹서버"))),
		search.Put(doc(monitor, tn, at(1), name("모니터"))),
		search.Put(doc(garden, tn, at(1), name("the garden robot"))),
		search.Put(doc(rack, tn, at(1), name("gpu 랙"))),
	}))

	x.Equal([]pdid.Id{chair}, find(t, e, "의자를"), "a word with a particle")
	x.Equal([]pdid.Id{server}, find(t, e, "서버"), "a compound by its last word")
	x.Equal([]pdid.Id{monitor}, find(t, e, "모니떠"), "a letter wrong")
	x.Equal([]pdid.Id{chair}, find(t, e, "회의실의"), "the start of the value")
	x.Equal([]pdid.Id{garden}, find(t, e, "gard"), "a word begun")
	x.Equal([]pdid.Id{garden}, find(t, e, "rden ro"), "a fragment")
	x.Equal([]pdid.Id{rack}, find(t, e, "랙 gpu"), "both words of two")
}

// TestEveryWordIsTheEnginesAndAnIndexAnswersBoth: two engines of one
// deployment in one process, one told to find by every word and one not, ask
// one index each in its own way -- the option is the engine's, and changes
// nothing of what was indexed.
func TestEveryWordIsTheEnginesAndAnIndexAnswersBoth(t *testing.T) {
	x := require.New(t)
	p := piecesOf(t)
	every := deployment(t, "pieces", findingByEveryWord)
	for range 2 {
		x.Equal([]pdid.Id{p.code}, find(t, every, "e2e-abc12"))
		x.Equal([]pdid.Id{p.code, p.server, p.kb2}, find(t, p.e, "e2e-abc12"))
	}
}
