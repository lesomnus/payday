package pdgen

import (
	"google.golang.org/protobuf/compiler/protogen"
)

// EmitGeneralWrite writes which methods are this app's general writes: the
// `Patch` and the `Apply` of each entity whose schema asks for it, and nothing
// else.
//
// A deployment closes them to callers (`config.ServerConfig.Closed`), and the
// name alone does not say which they are. An entity with no `apply` may be
// given an RPC of the app's called that by an overlay, and a service written by
// hand may have one; what such an RPC may do is the app's to say (see
// [Entity.isWrite]). Only the schema tells the two apart, so the answer is
// generated.
//
// The app passes it where the chain is built, rather than the generated
// package registering it from an `init`: an app that raised payday and did not
// generate again would have registered nothing, and its general writes would be
// open with nobody told. Passed, that app does not compile.
//
// It is written for an app with no general write too, since the app's
// `serve.go` names it whatever the schema holds.
func EmitGeneralWrite(g *protogen.GeneratedFile, s *Schema, root protogen.GoImportPath) {
	g.P("// GeneralWrite reports whether a method is one of this app's general writes:")
	g.P("// the generated Patch or Apply of an entity that has one. `Patch` takes a field")
	g.P("// per property and `Apply` a patch document, and between them they can write")
	g.P("// anything the schema holds, so a deployment closes them to callers unless it")
	g.P("// says `server.allow_general_writes`:")
	g.P("//")
	g.P("//	WithUnary(grpcx.ClosedUnary(c.Server.Closed(pd.GeneralWrite)))")
	g.P("//")
	g.P("// An RPC of the app's own is none of them, whatever it is called, and neither is")
	g.P("// one of another app: a server with the services of two apps asks the function of")
	g.P("// each.")
	g.P("func GeneralWrite(method string) bool {")
	methods := []any{}
	for _, v := range s.Sorted() {
		for _, rpc := range []string{"Patch", "Apply"} {
			if v.isWrite(rpc) {
				methods = append(methods, root.Ident(v.GoName()+"Service_"+rpc+"_FullMethodName"))
			}
		}
	}
	if len(methods) > 0 {
		g.P("	switch method {")
		for i, m := range methods {
			head, tail := "		", ","
			if i == 0 {
				head = "	case "
			}
			if i == len(methods)-1 {
				tail = ":"
			}
			g.P(head, m, tail)
		}
		g.P("		return true")
		g.P("	}")
		g.P("")
	}
	g.P("	return false")
	g.P("}")
	g.P("")
}
