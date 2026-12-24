package pdgen

import (
	"fmt"
	"strconv"

	"google.golang.org/protobuf/compiler/protogen"

	"github.com/lesomnus/payday/pdpb"
)

// notForCallers is what the schema says of the generated write `rpc` in
// `closed`, and nil for one it does not close. `add` is an AddMany's too, as
// it is where the entity's `rpc` asks for either.
//
// It is apart from [Entity.closed], which is the gate's: that one is every
// write of an entity in no tenant, and is what nobody said rather than what
// somebody did.
func (v *Entity) notForCallers(rpc string) *pdpb.Entity_Closed_Verb {
	if !v.isWrite(rpc) {
		return nil
	}

	c := v.Opts.GetClosed()
	switch rpc {
	case "Add", "AddMany":
		return c.GetAdd()
	case "Patch":
		return c.GetPatch()
	case "Apply":
		return c.GetApply()
	case "Erase":
		return c.GetErase()
	}

	return nil
}

// Closes is each generated write the schema closes, as `Entity.Verb`.
func (s *Schema) Closes() []string {
	var vs []string
	for _, v := range s.Sorted() {
		for _, rpc := range []string{"Add", "AddMany", "Patch", "Apply", "Erase"} {
			if v.notForCallers(rpc) != nil {
				vs = append(vs, v.GoName()+"."+rpc)
			}
		}
	}

	return vs
}

// checkClosed refuses a `closed` that closes nothing: a verb the entity's
// `rpc` does not have, and one that names no verb at all.
func (s *Schema) checkClosed() error {
	for _, v := range s.Entities {
		if !v.Opts.HasClosed() {
			continue
		}

		c, any := v.Opts.GetClosed(), false
		for _, w := range []struct {
			verb, rpc string
			said      bool
		}{
			{"add", "Add", c.HasAdd()},
			{"patch", "Patch", c.HasPatch()},
			{"apply", "Apply", c.HasApply()},
			{"erase", "Erase", c.HasErase()},
		} {
			if w.said && !v.isWrite(w.rpc) {
				return fmt.Errorf("%s: closed: %s: its `rpc` has no %s to close to callers", v.FullName(), w.verb, w.rpc)
			}
			any = any || w.said
		}
		if !any {
			return fmt.Errorf("%s: closed: names no verb; say which of its writes are not for callers, "+
				"as `closed: {add: {why: ...}}`", v.FullName())
		}
	}

	return nil
}

// EmitClosed writes the layer that refuses the writes the schema closes.
//
// # Why it is a layer the app stacks, and not the gate's
//
// Because apps differ on the stack with no gate. One wants a job that adds
// such a row by hand refused as a caller is, and another wants its operator's
// shell to go on writing it. Stacked, that is a line of `serve.go`.
//
// # Why it is outermost
//
// What it refuses it refuses to everybody, so nothing has to be asked first.
// Beneath the gate a closed Add would first claim its files and read its
// edges, and be NotFound to one caller and Unimplemented to another.
//
// It is written for a schema that closes nothing as well, so that the line
// that stacks it is in every app and a verb closed later needs no other edit.
func EmitClosed(g *protogen.GeneratedFile, s *Schema, root protogen.GoImportPath) {
	g.P("// Closed is the layer that refuses the generated writes the schema says are")
	g.P("// not for callers (`closed: {add: {why: ...}}`), whoever asks. Every other")
	g.P("// RPC goes through it untouched.")
	g.P("//")
	g.P("// It goes last in the list, so it is asked first, and the app's own layers")
	g.P("// are beneath it: an operation of theirs writes through `Next()` and is not")
	g.P("// refused.")
	g.P("//")
	g.P("//	app.Build(walled, core.Build(), pd.AuditBuild(), pd.GateBuild(), pd.ClosedBuild())")
	g.P("type Closed struct {")
	g.P("	", root.Ident("Overlay"))
	g.P("}")
	g.P("")
	g.P("func NewClosed(next ", root.Ident("Server"), ") Closed {")
	g.P("	return Closed{", root.Ident("NewOverlay"), "(next)}")
	g.P("}")
	g.P("")
	g.P("var _ ", root.Ident("Server"), " = Closed{}")
	g.P("")
	g.P("// WithDriver answers with this stack running on `drv`; see [Gate.WithDriver].")
	g.P("func (s Closed) WithDriver(drv ", pkgDialect.Ident("Driver"), ") (", root.Ident("Server"), ", error) {")
	g.P("	next, err := ", pkgEnttx.Ident("Rebind"), "(s.Next(), drv)")
	g.P("	if err != nil {")
	g.P("		return nil, err")
	g.P("	}")
	g.P("")
	g.P("	return NewClosed(next), nil")
	g.P("}")
	g.P("")
	g.P("// ClosedBuild makes a builder of this layer so that it can be stacked.")
	g.P("func ClosedBuild() ", root.Ident("Builder"), " { return closedBuilder{} }")
	g.P("")
	g.P("type closedBuilder struct{}")
	g.P("")
	g.P("func (closedBuilder) Build(next ", root.Ident("Server"), ") (", root.Ident("Server"), ", error) {")
	g.P("	return NewClosed(next), nil")
	g.P("}")
	g.P("")

	for _, e := range s.Sorted() {
		name := e.GoName()
		svc := root.Ident(name + "ServiceServer")

		// The service alone and not the layer's struct beside it, as the
		// gate's `guarded<E>` is: there is no name for the two to share.
		wrap := "closed" + name
		begun := false
		for _, v := range s.rpcs {
			if v.Entity != name {
				continue
			}
			c := e.notForCallers(v.Rpc)
			if c == nil {
				continue
			}
			if !begun {
				begun = true
				g.P("func (s Closed) ", name, "() ", svc, " { return ", wrap, "{s.Next().", name, "()} }")
				g.P("")
				g.P("type ", wrap, " struct{ ", svc, " }")
				g.P("")
			}

			why := ""
			if w := c.GetWhy(); w != "" {
				why = ", " + strconv.Quote(w)
			}
			g.P("func (", wrap, ") ", v.Rpc, "(", pkgCtx.Ident("Context"), ", *", v.In, ") (*", v.Out, ", error) {")
			g.P("	return nil, ", pkgGrpcx.Ident("ErrClosed"), "(", root.Ident(v.Const), why, ")")
			g.P("}")
			g.P("")
		}
	}
}
