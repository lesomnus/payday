package pdtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lesomnus/payday/frame"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/relation"
)

// The Engine is held here to what it says of itself, through a Guard made as
// an app makes one: what reaches an engine is what the Guard hands it, and
// what an app sees is what the Guard makes of its answer. The test app's own
// relation tests are its other users.

const (
	robotDomain pdid.Domain = 201
	cellDomain  pdid.Domain = 202
)

func init() {
	pdid.Register("pdtest.Robot", robotDomain, "pdtest-robot")
	pdid.Register("pdtest.Cell", cellDomain, "pdtest-cell")
}

// guard is a Guard over `c` that asks about both entities.
func guard(t *testing.T, c relation.Checker) *relation.Guard {
	t.Helper()
	g, err := relation.New(c, relation.Options{Entities: []string{"*.*"}, Timeout: 50 * time.Millisecond, Log: slog.New(slog.DiscardHandler)},
		relation.NewNames(
			relation.Name{Entity: "pdtest.Robot", Type: "robot", Domain: robotDomain},
			relation.Name{Entity: "pdtest.Cell", Type: "cell", Domain: cellDomain},
		),
		[]string{"pdtest.Robot", "pdtest.Cell"}, nil)
	require.NoError(t, err)
	return g
}

// caller is a context a Guard has somebody to ask about in.
func caller(t *testing.T) context.Context {
	return frame.Into(t.Context(), frame.New(pdid.New(robotDomain), pdid.New(cellDomain), frame.Whole()))
}

func read(id pdid.Id, entity string) relation.Item {
	return relation.Item{Action: relation.Read, Entity: entity, Object: id}
}

// TestAnEngineRefusesWhatItIsTold: nothing at first; then each way of being
// told, alone, and an item refused when any of them refuses it.
func TestAnEngineRefusesWhatItIsTold(t *testing.T) {
	a, b, c := pdid.New(robotDomain), pdid.New(robotDomain), pdid.New(cellDomain)
	items := []relation.Item{
		read(a, "pdtest.Robot"),
		read(b, "pdtest.Robot"),
		{Action: relation.Patch, Entity: "pdtest.Robot", Object: b},
		read(c, "pdtest.Cell"),
	}
	for _, tt := range []struct {
		name string
		told func(*Engine)
		want []bool
	}{
		{"nothing", func(*Engine) {}, []bool{true, true, true, true}},
		{"an object", func(e *Engine) { e.Refuse(b) }, []bool{true, false, false, true}},
		{"an action", func(e *Engine) { e.RefuseAction(relation.Patch) }, []bool{true, true, false, true}},
		{"an entity", func(e *Engine) { e.RefuseEntity("pdtest.Cell") }, []bool{true, true, true, false}},
		{"an action of an entity", func(e *Engine) { e.RefuseActionOf(relation.Read, "pdtest.Robot") }, []bool{false, false, true, true}},
		{"everything", func(e *Engine) { e.RefuseAll() }, []bool{false, false, false, false}},
		{"a function", func(e *Engine) {
			e.RefuseWith(func(_ relation.Query, v relation.Item) bool { return v.Object == a })
		}, []bool{false, true, true, true}},
		{"two, either refusing", func(e *Engine) {
			e.Refuse(a).RefuseAction(relation.Patch)
		}, []bool{false, true, false, true}},
		{"told and taken back", func(e *Engine) {
			e.Refuse(a).RefuseAll().RefuseWith(func(relation.Query, relation.Item) bool { return true }).Allow()
		}, []bool{true, true, true, true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := NewEngine(t)
			tt.told(e)
			got, err := guard(t, e).Check(caller(t), "/pdtest.RobotService/Get", items)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

// TestWhatAnEngineListsIsWhatItWouldCheck: a Lister and a Checker that
// disagree are a fake no adapter is, so the Engine lists what it would let
// a read of through. Every object while nothing can refuse one of the entity;
// none when a read of every one is refused; and with particular objects
// refused, the rows it was told of that a read of is allowed -- failing,
// rather than guessing, when it was told of none.
func TestWhatAnEngineListsIsWhatItWouldCheck(t *testing.T) {
	a, b := pdid.New(robotDomain), pdid.New(robotDomain)
	cell := pdid.New(cellDomain)
	list := func(t *testing.T, e *Engine, entity string) ([]pdid.Id, bool, error) {
		t.Helper()
		return guard(t, e).Readable(caller(t), "/pdtest.RobotService/List", entity)
	}

	t.Run("nothing refused", func(t *testing.T) {
		ids, all, err := list(t, NewEngine(t).Refuse(cell), "pdtest.Robot")
		require.NoError(t, err)
		require.True(t, all, "an object of another entity refused narrowed this one")
		require.Empty(t, ids)
	})
	for name, e := range map[string]*Engine{
		"everything":          NewEngine(t).RefuseAll(),
		"reads":               NewEngine(t).RefuseAction(relation.Read),
		"the entity":          NewEngine(t).RefuseEntity("pdtest.Robot"),
		"reads of the entity": NewEngine(t).RefuseActionOf(relation.Read, "pdtest.Robot"),
	} {
		t.Run(name, func(t *testing.T) {
			ids, all, err := list(t, e.Exist(a, b), "pdtest.Robot")
			require.NoError(t, err)
			require.False(t, all)
			require.Empty(t, ids)
		})
	}
	t.Run("a write refused narrows no read", func(t *testing.T) {
		_, all, err := list(t, NewEngine(t).RefuseActionOf(relation.Patch, "pdtest.Robot"), "pdtest.Robot")
		require.NoError(t, err)
		require.True(t, all)
	})
	t.Run("an object refused", func(t *testing.T) {
		e := NewEngine(t).Refuse(a).Exist(a, b, cell)
		ids, all, err := list(t, e, "pdtest.Robot")
		require.NoError(t, err)
		require.False(t, all)
		require.Equal(t, []pdid.Id{b}, ids, "what it lists is not what it would check")
		allowed, err := guard(t, e).Check(caller(t), "/pdtest.RobotService/Get", []relation.Item{read(a, "pdtest.Robot"), read(b, "pdtest.Robot")})
		require.NoError(t, err)
		require.Equal(t, []bool{false, true}, allowed)
	})
	t.Run("a function", func(t *testing.T) {
		e := NewEngine(t).Exist(a, b).RefuseWith(func(q relation.Query, v relation.Item) bool {
			return v.Action == relation.Read && v.Object == b && q.Method == "/pdtest.RobotService/List"
		})
		ids, _, err := list(t, e, "pdtest.Robot")
		require.NoError(t, err)
		require.Equal(t, []pdid.Id{a}, ids)
	})
	// Unable to list honestly, it fails the test, saying how to tell it
	// enough: the Guard's Unavailable would carry none of that.
	for name, told := range map[string]func(*Engine){
		"told no rows": func(e *Engine) { e.Refuse(a) },
		"a function refusing only writes, told no rows": func(e *Engine) {
			e.RefuseWith(func(_ relation.Query, v relation.Item) bool { return v.Action == relation.Patch })
		},
	} {
		t.Run(name, func(t *testing.T) {
			tb := &caught{TB: t}
			e := NewEngine(tb)
			told(e)
			_, _, err := list(t, e, "pdtest.Robot")
			require.Equal(t, codes.Unavailable, status.Code(err), "%v", err)
			require.Len(t, tb.errs, 1, "the test was not failed")
			require.Contains(t, tb.errs[0], "call Exist")
			_, _, err = e.Readable(caller(t), relation.Listing{Entity: "pdtest.Robot"})
			require.ErrorIs(t, err, ErrUnlistable)
		})
	}
	t.Run("told otherwise", func(t *testing.T) {
		e := NewEngine(t).RefuseAll().ListWith(func(relation.Listing) ([]pdid.Id, bool) { return []pdid.Id{a}, false })
		ids, _, err := list(t, e, "pdtest.Robot")
		require.NoError(t, err)
		require.Equal(t, []pdid.Id{a}, ids)
	})
}

// caught is a test whose failures are kept rather than failed.
type caught struct {
	testing.TB
	mu   sync.Mutex
	errs []string
}

func (c *caught) Error(args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.errs = append(c.errs, fmt.Sprint(args...))
}

// TestAnEngineCanBeAChecker: an adapter with no Lister is a configuration an
// app may have, and the Guard made from one refuses an open list.
func TestAnEngineCanBeAChecker(t *testing.T) {
	e := NewEngine(t)
	c := e.Checker()
	_, ok := c.(relation.Lister)
	require.False(t, ok)
	_, _, err := guard(t, c).Readable(caller(t), "/pdtest.RobotService/List", "pdtest.Robot")
	require.Equal(t, codes.Unimplemented, status.Code(err))

	e.RefuseAll()
	got, err := guard(t, c).Check(caller(t), "/pdtest.RobotService/Get", []relation.Item{read(pdid.New(robotDomain), "pdtest.Robot")})
	require.NoError(t, err)
	require.Equal(t, []bool{false}, got, "the Checker is not the engine's")
	require.Equal(t, 1, e.Checks())
}

// TestAnEngineKeepsWhatItWasAsked: every Check and Readable, as the Guard
// handed them, from many goroutines at once, until it is reset.
func TestAnEngineKeepsWhatItWasAsked(t *testing.T) {
	e := NewEngine(t)
	g := guard(t, e)
	ctx := caller(t)
	robot, cell := pdid.New(robotDomain), pdid.New(cellDomain)

	const n = 16
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			_, err := g.Check(ctx, "/pdtest.RobotService/Get", []relation.Item{read(robot, "pdtest.Robot"), read(cell, "pdtest.Cell")})
			require.NoError(t, err)
			_, _, err = g.Readable(ctx, "/pdtest.CellService/List", "pdtest.Cell")
			require.NoError(t, err)
		})
	}
	wg.Wait()

	require.Equal(t, n, e.Checks())
	require.Len(t, e.Queries(), n)
	require.Len(t, e.Listings(), n)
	require.Len(t, e.Items("pdtest.Robot"), n)
	for _, v := range e.Items("pdtest.Robot") {
		require.Equal(t, relation.Read, v.Action)
		require.Equal(t, "pdtest.Robot", v.Entity)
		require.Equal(t, "robot", v.Type, "as the Guard handed it")
		require.Equal(t, robot, v.Object)
	}
	q := e.Queries()[0]
	require.Equal(t, "/pdtest.RobotService/Get", q.By)
	require.NotNil(t, q.Frame)
	require.Equal(t, "pdtest.Cell", e.Listings()[0].Entity)

	e.Reset()
	require.Zero(t, e.Checks())
	require.Empty(t, e.Listings())
	require.Empty(t, e.Items("pdtest.Robot"))
}

// TestAnEngineFailsAsItIsTold: an error, a panic, an answer too slow and one
// of the wrong length, each failing the call as the Guard says it fails one --
// never an answer -- and each taken away.
func TestAnEngineFailsAsItIsTold(t *testing.T) {
	items := []relation.Item{read(pdid.New(robotDomain), "pdtest.Robot"), read(pdid.New(robotDomain), "pdtest.Robot")}
	for _, tt := range []struct {
		name   string
		told   func(*Engine)
		check  codes.Code
		listed codes.Code
	}{
		{"an error", func(e *Engine) { e.Fail(errors.New("down")) }, codes.Unavailable, codes.Unavailable},
		{"a panic", func(e *Engine) { e.Panic("down") }, codes.Unavailable, codes.Unavailable},
		{"a delay", func(e *Engine) { e.Delay(time.Minute) }, codes.DeadlineExceeded, codes.DeadlineExceeded},
		{"a short answer", func(e *Engine) { e.Short(true) }, codes.Unavailable, codes.OK},
		{"before", func(e *Engine) {
			e.Before(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
		}, codes.DeadlineExceeded, codes.DeadlineExceeded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := NewEngine(t)
			tt.told(e)
			g := guard(t, e)
			_, err := g.Check(caller(t), "/pdtest.RobotService/Get", items)
			require.Equal(t, tt.check, status.Code(err), "%v", err)
			_, _, err = g.Readable(caller(t), "/pdtest.RobotService/List", "pdtest.Robot")
			require.Equal(t, tt.listed, status.Code(err), "%v", err)
			require.Equal(t, 1, e.Checks(), "a failure was not recorded")

			e.Heal()
			got, err := g.Check(caller(t), "/pdtest.RobotService/Get", items)
			require.NoError(t, err)
			require.Equal(t, []bool{true, true}, got)
		})
	}

	t.Run("a delay shorter than the deadline", func(t *testing.T) {
		e := NewEngine(t).Delay(time.Millisecond)
		_, err := guard(t, e).Check(caller(t), "/pdtest.RobotService/Get", items)
		require.NoError(t, err)
	})
}

// TestRefusedWriteIsTheGuards: the walk knows a refused write by its words,
// which the Guard does not export; these are the same words.
func TestRefusedWriteIsTheGuards(t *testing.T) {
	var logs bytes.Buffer
	g, err := relation.New(NewEngine(t), relation.Options{Entities: []string{"*.*"}, Log: slog.New(slog.NewTextHandler(&logs, nil))},
		relation.NewNames(relation.Name{Entity: "pdtest.Robot", Type: "robot", Domain: robotDomain}), []string{"pdtest.Robot"}, nil)
	require.NoError(t, err)
	err = g.Refused(t.Context(), "/pdtest.RobotService/Add", relation.Item{Action: relation.Add, Entity: "pdtest.Robot"})
	require.Equal(t, codes.PermissionDenied, status.Code(err))
	require.Equal(t, refusedWrite, status.Convert(err).Message())
}

// TestAnEngineAskedAfterItsTestEndedDoesNotPanic: a server outlives its test
// by a moment, and a Lister it asks then cannot fail the test -- failing a
// finished test panics -- so it answers the error alone.
func TestAnEngineAskedAfterItsTestEndedDoesNotPanic(t *testing.T) {
	var e *Engine
	t.Run("ended", func(t *testing.T) { e = NewEngine(t).Refuse(pdid.New(robotDomain)) })
	_, _, err := e.Readable(caller(t), relation.Listing{Entity: "pdtest.Robot"})
	require.ErrorIs(t, err, ErrUnlistable)
}
