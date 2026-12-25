package pdcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/lesomnus/xli"
	"github.com/lesomnus/xli/arg"
	"github.com/lesomnus/xli/flg"
	"github.com/lesomnus/z"
)

// NewCmdRoot is `pd`.
func NewCmdRoot() *xli.Command {
	return &xli.Command{
		Name:  "pd",
		Brief: "generate and check a payday app",
		Synop: "pd <command>",

		Commands: []*xli.Command{
			NewCmdGen(),
			NewCmdDoctor(),
			NewCmdEntity(),
			NewCmdNew(),
			NewCmdSandbox(),
			NewCmdUpgrade(),
			NewCmdVersions(),
			NewCmdBuf(),
		},

		Handler: xli.RequireSubcommand(),
	}
}

// NewCmdBuf is `pd buf`: the buf every generation runs, for what an app does
// with buf itself -- an API module of its own that it lints, formats and
// checks for breaks.
//
// That work wants the buf a generation runs for the reason that one is pinned
// ([BufVersion]): two bufs disagree about what a schema compiles to and where
// the formatter breaks a line, so a check made with another is a check of
// something no generation made. And finding one is how an app got it wrong: a
// script took the highest version in `pd`'s cache, which on a machine that has
// run more than one payday is the newest one's buf, whichever the app is on.
//
// So it asks what `pd gen` asks -- [Buf]: the cache, a fetch checked against
// its digest, [BufEnv] -- and then hands buf the rest of the line as it was
// written, its flags and its `--help` included (see [line]). The streams and
// the exit status are buf's too: `buf lint` and `buf breaking` answer 100 for
// what they found, and a script tells that from a buf that never ran by the
// number. It needs no app, and runs in the directory it is run in.
func NewCmdBuf() *xli.Command {
	return &xli.Command{
		Name:  "buf",
		Brief: "run the buf every generation runs, with the rest of the line",
		Synop: "pd buf [ARGS...]",

		Args: arg.Args{
			&arg.Remains{
				Name:     "ARGS",
				Brief:    "buf's own arguments, passed as they are",
				Optional: true,
			},
		},

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			args, _ := arg.Get[[]string](cmd, "ARGS")

			return runBuf(ctx, args, cmd.ReadCloser, cmd.Writer, cmd.ErrWriter)
		}),
	}
}

// line is a command line as the tree is to read it.
//
// What follows `buf` is buf's, so it goes after `--`, which is how xli is told
// that the rest of a line is not its to read. Read as pd's, `pd buf --version`
// is pd refusing a flag it does not have, `pd buf lint --error-format json` a
// flag after an argument, and `pd buf --help` pd's help where buf's was asked
// for.
func line(args []string) []string {
	if len(args) == 0 || args[0] != "buf" {
		return args
	}

	return append([]string{"buf", "--"}, args[1:]...)
}

// NewCmdGen is `pd gen`.
func NewCmdGen() *xli.Command {
	return &xli.Command{
		Name:  "gen",
		Brief: "generate everything the schema says",
		Synop: "pd gen [--check] [--ts] [DIR]",

		Flags: flg.Flags{
			&flg.Switch{
				Name:  "check",
				Brief: "write nothing: say what a generation would change, and fail if it would change anything",
			},
			&flg.Switch{
				Name:  "ts",
				Brief: "also write the TypeScript half: messages and service descriptors",
			},
		},
		Args: arg.Args{
			&arg.String{
				Name:     "DIR",
				Brief:    "the app; the working directory by default",
				Optional: true,
			},
		},

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			l, err := discover(cmd)
			if err != nil {
				return err
			}

			ts, _ := flg.Find[bool](cmd, "ts")

			g := Gen{Layout: l, Log: cmd}
			if v, ok := flg.Find[bool](cmd, "check"); !ok || !v {
				if err := g.Run(ctx); err != nil {
					return err
				}
				if ts {
					return g.Ts(ctx)
				}

				return nil
			}

			// Quiet, since the steps are not the answer here.
			g.Log = nil

			// One answer for both halves, because what a caller wants to know
			// is whether the tree is in step, not which half of it was not.
			check, fix := g.Check, "go tool pd gen"
			if ts {
				check, fix = g.CheckTs, "go tool pd gen --ts"
			}

			vs, err := check(ctx)
			if err != nil {
				return err
			}
			if len(vs) == 0 {
				cmd.Println("pd: the generated code is what the schema says")
				return nil
			}

			for _, v := range vs {
				cmd.Printf("  %-14s %s\n", v.How, v.Path)
			}

			// The tree is as it was, so this says what brings it in step, as
			// it is typed from here.
			if dir, _ := arg.Get[string](cmd, "DIR"); dir != "" {
				fix += " " + dir
			}
			what := "files are"
			if len(vs) == 1 {
				what = "file is"
			}

			return fmt.Errorf("%d %s not in step with the schema; `%s` brings the tree in step", len(vs), what, fix)
		}),
	}
}

// NewCmdDoctor is `pd doctor`.
//
// It fails on what stops a generation. `--strict` is for a CI that wants the
// rest held to as well, and `--accept` names what somebody has read and decided
// about ([unaccepted]).
func NewCmdDoctor() *xli.Command {
	return &xli.Command{
		Name:  "doctor",
		Brief: "say what would go wrong before it does",
		Synop: "pd doctor [--strict [--accept FILE]] [DIR]",

		Flags: flg.Flags{
			&flg.Switch{
				Name:  "strict",
				Brief: "fail on anything found, and not only on what would stop a generation",
			},
			&flg.String{
				Name:  "accept",
				Brief: "with --strict, a file of findings not to fail on: the first line of each, one a line",
			},
		},
		Args: arg.Args{
			&arg.String{
				Name:     "DIR",
				Brief:    "the app; the working directory by default",
				Optional: true,
			},
		},

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			strict, _ := flg.Find[bool](cmd, "strict")
			file, accepting := flg.Find[string](cmd, "accept")
			if accepting && !strict {
				return &xli.UsageError{Cmd: cmd, Err: errors.New("--accept says what --strict does not fail on, and there is no --strict")}
			}

			l, err := discover(cmd)
			if err != nil {
				return err
			}

			vs := Doctor(ctx, l)
			if accepting {
				b, err := os.ReadFile(file)
				if err != nil {
					return err
				}

				left, stale := unaccepted(vs, string(b))
				if n := len(vs) - len(left); n > 0 {
					cmd.Printf("pd: %d accepted in %s\n", n, file)
				}
				for _, v := range stale {
					cmd.Printf("pd: stale in %s, nothing found says it: %s\n", file, v)
				}
				if len(vs) > 0 && len(left) == 0 {
					return nil
				}
				vs = left
			}
			if len(vs) == 0 {
				cmd.Printf("pd: %s looks like an app that generates\n", l.Module)
				return nil
			}

			var fatal int
			for _, v := range vs {
				if v.Fatal {
					fatal++
				}

				cmd.Printf("\n%s\n", v)
			}
			if fatal > 0 {
				return fmt.Errorf("%d of %d would stop a generation", fatal, len(vs))
			}
			if strict {
				return fmt.Errorf("%d found, and --strict fails on any that is not accepted", len(vs))
			}

			return nil
		}),
	}
}

// NewCmdUpgrade is `pd upgrade`: what this payday needs of an app, met by the
// tools that own it.
func NewCmdUpgrade() *xli.Command {
	return &xli.Command{
		Name:  "upgrade",
		Brief: "move what the app's page has below payday's floors to what payday builds with",
		Synop: "pd upgrade [--dry-run] [--payday VERSION] [DIR]",

		Flags: flg.Flags{
			&flg.Switch{
				Name:  "dry-run",
				Brief: "say what would run, and run none of it",
			},
			&flg.String{
				Name:  "payday",
				Brief: "first move the app to this payday -- a version, a commit or latest -- and then meet its floors and generate with it",
			},
		},
		Args: arg.Args{
			&arg.String{
				Name:     "DIR",
				Brief:    "the app; the working directory by default",
				Optional: true,
			},
		},

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			l, err := discover(cmd)
			if err != nil {
				return err
			}

			dry, _ := flg.Find[bool](cmd, "dry-run")
			payday, _ := flg.Find[string](cmd, "payday")

			return Upgrade{Layout: l, Log: cmd, DryRun: dry, Payday: payday}.Run(ctx)
		}),
	}
}

// NewCmdVersions is `pd versions`: the floors and targets this payday holds a
// page to, and what the app has of each.
func NewCmdVersions() *xli.Command {
	return &xli.Command{
		Name:  "versions",
		Brief: "the oldest versions of the page's packages this payday builds with, and what it moves them to",
		Synop: "pd versions [--json] [DIR]",

		Flags: flg.Flags{
			&flg.Switch{
				Name:  "json",
				Brief: "one object per package, for a script",
			},
		},
		Args: arg.Args{
			&arg.String{
				Name:     "DIR",
				Brief:    "the app, whose versions are said beside them; the working directory by default",
				Optional: true,
			},
		},

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			vs, err := versions(ctx, cmd)
			if err != nil {
				return err
			}

			if v, _ := flg.Find[bool](cmd, "json"); v {
				b, err := json.MarshalIndent(vs, "", "  ")
				if err != nil {
					return err
				}
				cmd.Println(string(b))
				return nil
			}

			cmd.Printf("%-26s %-9s %-9s %-9s %s\n", "package", "floor", "target", "have", "why")
			for _, v := range vs {
				have := v.Have
				switch {
				case have == "":
					have = "-"
				case v.Below:
					have += " !"
				}
				target := v.Target
				if target == "" {
					target = "-"
				}
				cmd.Printf("%-26s %-9s %-9s %-9s %s\n", v.Name, v.Floor, target, have, v.Why)
			}

			return nil
		}),
	}
}

// versionRow is one row of `pd versions`.
type versionRow struct {
	Name    string `json:"name"`
	Floor   string `json:"floor"`
	Target  string `json:"target,omitempty"`
	Section string `json:"section,omitempty"`
	Have    string `json:"have,omitempty"`
	Below   bool   `json:"below,omitempty"`
	Why     string `json:"why"`
}

func versions(ctx context.Context, cmd *xli.Command) ([]versionRow, error) {
	targets, err := Targets()
	if err != nil {
		return nil, err
	}

	// An app is optional here: the floors are this payday's, and asked from
	// anywhere they are still the answer.
	var page map[string]Have
	if l, err := discover(cmd); err == nil {
		if page, _, err = Page(l); err != nil {
			return nil, err
		}
	}

	vs := []versionRow{}
	for _, f := range Floors {
		t := targets[f.Name]
		v := versionRow{Name: f.Name, Floor: f.Minimum, Target: t.Range, Section: t.Section, Why: f.Why}
		if h, ok := page[f.Name]; ok {
			v.Have = h.Version()
			v.Below = v.Have != "" && older(v.Have, f.Minimum)
		}
		vs = append(vs, v)
	}

	node := versionRow{Name: "node", Floor: NodeFloor, Why: NodeWhy, Have: NodeVersion(ctx)}
	node.Below = node.Have != "" && older(node.Have, NodeFloor)

	return append(vs, node), nil
}

// NewCmdNew is `pd new`: an app to start from.
//
// What it writes is what a person writes, and nothing generated -- `pd gen`
// fills the rest in. That is not laziness: a template with generated code in it
// is a template carrying the output of one version of the generators, and the
// first thing anybody does with it is regenerate.
func NewCmdNew() *xli.Command {
	return &xli.Command{
		Name:  "new",
		Brief: "write an app to start from",
		Synop: "pd new [--name NAME] [--setup] MODULE [DIR]",

		Flags: flg.Flags{
			&flg.String{
				Name:  "name",
				Brief: "what the app is called; the last segment of the module by default",
			},
			&flg.Switch{
				Name:  "setup",
				Brief: "also fetch the generators and buf's dependencies, which needs the network",
			},
		},
		Args: arg.Args{
			&arg.String{Name: "MODULE", Brief: "the Go module path, e.g. github.com/acme/thing"},
			&arg.String{Name: "DIR", Brief: "where to write it; named after the app by default", Optional: true},
		},

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			module, _ := arg.Get[string](cmd, "MODULE")
			dir, _ := arg.Get[string](cmd, "DIR")
			name, _ := flg.Find[string](cmd, "name")

			n := New{Dir: dir, Module: module, Name: name}
			if err := n.Write(); err != nil {
				return err
			}

			cmd.Printf("pd: %s is in %s\n\n", module, n.Where())

			if setup, _ := flg.Find[bool](cmd, "setup"); setup {
				if err := n.Setup(ctx, cmd); err != nil {
					return err
				}

				cmd.Printf("\n    cd %s\n", n.Where())
				cmd.Println("    go tool pd gen .")
				cmd.Println("    go mod tidy")
				cmd.Printf("    go run ./cmd/%s serve\n", n.Called())

				return nil
			}

			// The order is not guessable and getting it wrong is a confusing
			// failure: `go mod tidy` cannot run until the generated packages
			// exist, and they cannot be generated until the tools are there --
			// so a tidy first fails trying to fetch this app's own packages
			// from a repository nobody has pushed.
			for _, v := range n.Steps() {
				cmd.Printf("    %s\n", v)
			}

			return nil
		}),
	}
}

// NewCmdSandbox is `pd sandbox`.
func NewCmdSandbox() *xli.Command {
	return &xli.Command{
		Name:  "sandbox",
		Brief: "run this app inside the page it serves",
		Synop: "pd sandbox <command>",

		Commands: []*xli.Command{NewCmdSandboxInit(), NewCmdSandboxBuild()},

		Handler: xli.RequireSubcommand(),
	}
}

// NewCmdSandboxInit is `pd sandbox init`.
//
// It is not part of `pd new`, and that is a decision rather than an omission.
// The sandbox is only worth having to somebody building the page as well, and
// it is not free to everybody else: `wasm/main.go` makes
// `github.com/lesomnus/grpc-dgram` a direct requirement of the app, which is a
// module payday itself does not depend on. `pd new` writing `ts/` to everybody
// is not the same imposition -- an unused directory costs nothing, and an
// unused module requirement is in `go.mod`, in the sums, and in every audit of
// what this app depends on.
//
// So there is one path to a sandbox and it is this, which also means it cannot
// rot the way a second one would: an app that started without a page and grew
// one runs exactly what a new app would have run.
func NewCmdSandboxInit() *xli.Command {
	return &xli.Command{
		Name:  "init",
		Brief: "write the second entry point and the page's half of it",
		Synop: "pd sandbox init [--schema] [DIR]",

		Flags: flg.Flags{
			&flg.Switch{
				Name:  "schema",
				Brief: "write only wasm/schema, the tables as a script, into an app that has a sandbox without it",
			},
		},
		Args: arg.Args{
			&arg.String{Name: "DIR", Brief: "the app; the working directory by default", Optional: true},
		},

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			l, err := discover(cmd)
			if err != nil {
				return err
			}

			init, where := Sandbox{Layout: l}.Init, fmt.Sprintf("the sandbox is in %s and %s", l.Rel(DirWasm), l.Rel("ts", "src"))
			if v, _ := flg.Find[bool](cmd, "schema"); v {
				init, where = Sandbox{Layout: l}.InitSchema, "the sandbox's tables are in "+l.Rel(DirSchema)
			}

			vs, err := init()
			if err != nil {
				return err
			}

			cmd.Printf("pd: %s\n\n", where)
			for _, v := range vs {
				cmd.Printf("    %s\n", v)
			}

			return nil
		}),
	}
}

// NewCmdSandboxBuild is `pd sandbox build`.
//
// Without a flag it writes what the page `pd sandbox init` writes asks for, where
// it asks for it. `--out` is for another app's page, which starts this app's
// sandbox beside its own and says where it is itself.
func NewCmdSandboxBuild() *xli.Command {
	return &xli.Command{
		Name:  "build",
		Brief: "build what the page runs: the app for js/wasm, and the toolchain's wasm_exec.js",
		Synop: "pd sandbox build [-o DIR] [--deny PATTERN]... [DIR]",

		Flags: flg.Flags{
			&flg.String{
				Name:  "out",
				Alias: 'o',
				Brief: "the directory to write app.wasm and wasm_exec.js into; the app's ts/public by default",
			},
			&flg.Strings{
				Name:  "deny",
				Brief: "also refuse to build a sandbox that links this package: an import path, with `...` for any part of one",
			},
		},
		Args: arg.Args{
			&arg.String{Name: "DIR", Brief: "the app; the working directory by default", Optional: true},
		},

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			l, err := discover(cmd)
			if err != nil {
				return err
			}

			deny, _ := flg.Find[[]string](cmd, "deny")
			out, _ := flg.Find[string](cmd, "out")

			v, err := (Sandbox{Layout: l, Deny: deny, Out: out}).Build(ctx, cmd.Writer, cmd.ErrWriter)
			if err != nil {
				return err
			}

			cmd.Printf("pd: wrote %s and %s, %.1f MB\n", v.Exec, v.Module, float64(v.Size)/(1<<20))

			return nil
		}),
	}
}

// NewCmdEntity is `pd entity`.
func NewCmdEntity() *xli.Command {
	return &xli.Command{
		Name:  "entity",
		Brief: "add an entity to the schema, or say what is there",
		Synop: "pd entity <command>",

		Commands: []*xli.Command{NewCmdEntityAdd(), NewCmdEntityList()},

		Handler: xli.RequireSubcommand(),
	}
}

// NewCmdEntityAdd is `pd entity add`.
//
// It saves almost no typing, and that is not what it is for. What it does is
// the two things a person adding the fourth entity gets wrong -- picking a
// domain nothing else has, and saying which side of the wall it is on -- and
// both of those fail in ways that are cheap here and expensive later.
func NewCmdEntityAdd() *xli.Command {
	return &xli.Command{
		Name:  "add",
		Brief: "write a new entity into the schema",
		// Flags first, because that is the shape the parser takes: a flag
		// written after an argument is refused. The tenancy group is bracketed
		// for the same reason the scaffold assumes one -- saying nothing is
		// behind the wall, not an omission.
		//
		// A synopsis is what may be written, so `--tenant` is not in it: the
		// parser takes it and the scaffold refuses it, and offering it as one
		// of the tenancies would be the help promising a schema `pd gen` will
		// not accept.
		Synop: "pd entity add [--tenanted|--global] [--watch] [--file FILE] NAME [DIR]",

		Flags: flg.Flags{
			&flg.Switch{Name: "tenanted", Brief: "its rows belong to a tenant, and the wall narrows every read"},
			// Taken so that asking for it is answered. payday ships the tenant
			// and copies it into every app, so there is no schema where a
			// second one generates -- and `unknown flag` sends the same person
			// to write `tenant: {}` by hand, which is the same refusal
			// arriving later from a generator with nowhere to go next.
			&flg.Switch{Name: "tenant", Brief: "refused: payday ships the tenant, and an app does not declare a second"},
			&flg.Switch{Name: "global", Brief: "not behind the wall, and said on purpose"},
			&flg.Switch{Name: "watch", Brief: "also a List and a Watch, with the version field a Watch needs"},
			&flg.String{Name: "file", Brief: "the .proto to write into; one named after the entity by default"},
		},
		Args: arg.Args{
			&arg.String{Name: "NAME", Brief: "the message, e.g. Robot"},
			&arg.String{Name: "DIR", Brief: "the app; the working directory by default", Optional: true},
		},

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			l, err := discover(cmd)
			if err != nil {
				return err
			}

			name, _ := arg.Get[string](cmd, "NAME")
			if name == "" {
				return fmt.Errorf("say what to call it")
			}

			e := Entity{Layout: l, Name: name}
			e.Tenanted, _ = flg.Find[bool](cmd, "tenanted")
			e.Tenant, _ = flg.Find[bool](cmd, "tenant")
			e.Global, _ = flg.Find[bool](cmd, "global")
			e.Watch, _ = flg.Find[bool](cmd, "watch")
			e.File, _ = flg.Find[string](cmd, "file")

			p, err := e.Add()
			if err != nil {
				return err
			}

			// The path `Add` actually wrote, rather than one rebuilt from the
			// pieces it was given. Rebuilding it is what printed
			// `proto/app/fleet.proto` for a file that went to
			// `proto/telemetry/` -- a second answer to a question already
			// answered, and the one a person reads.
			where := p
			if v, err := filepath.Rel(l.Work, p); err == nil {
				where = filepath.ToSlash(v)
			}

			cmd.Printf("pd: %s is in %s\n", name, where)
			cmd.Println("    write its fields, then `pd gen`")

			return nil
		}),
	}
}

// NewCmdEntityList is `pd entity list`: what this schema has, by domain.
//
// It is the reading half of the same problem. A domain is one byte inside every
// identifier this app hands out, and it is not written anywhere a person
// browses -- so "what is domain 9" is a question with no easy answer and a bad
// one is an identifier that names the wrong kind of thing.
func NewCmdEntityList() *xli.Command {
	return &xli.Command{
		Name:  "list",
		Brief: "say which entity holds which domain",
		Synop: "pd entity list [DIR]",

		Args: arg.Args{
			&arg.String{Name: "DIR", Brief: "the app; the working directory by default", Optional: true},
		},

		Handler: xli.OnRun(func(ctx context.Context, cmd *xli.Command, next xli.Next) error {
			l, err := discover(cmd)
			if err != nil {
				return err
			}

			vs, err := Domains(l)
			if err != nil {
				return err
			}

			for _, n := range SortedDomains(vs) {
				cmd.Printf("%3d  %s\n", n, vs[n])
			}

			return nil
		}),
	}
}

func discover(cmd *xli.Command) (Layout, error) {
	dir := "."
	if v, ok := arg.Get[string](cmd, "DIR"); ok && v != "" {
		dir = v
	}

	l, err := Discover(dir)
	if err != nil {
		return Layout{}, z.Err(err, "find the app")
	}

	return l, nil
}

// Main is `pd`, for a `main` that is one line.
func Main() {
	err := NewCmdRoot().Run(context.Background(), line(os.Args[1:]))
	if err == nil {
		return
	}

	// What a program `pd` ran had to say, it said on its own stderr, and its
	// status is the answer: `pd: exit status 100` would be pd talking over it.
	var status exitStatus
	if errors.As(err, &status) {
		os.Exit(int(status))
	}

	fmt.Fprintln(os.Stderr, "pd:", err)
	os.Exit(1)
}
