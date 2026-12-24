package pdcli_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/lesomnus/payday/internal/pdcli"
)

// TestAFailedGenerationLeavesTheContracts.
//
// A generation takes every contract away before it writes them again, so that
// none of the last run's is read by this one. One that failed in between left
// the app with none: a mistake in the schema was every `_svc.g.proto` deleted.
func TestAFailedGenerationLeavesTheContracts(t *testing.T) {
	x := require.New(t)

	l := genApp(t)

	// An entity to take out again below, and its contract.
	gadget := filepath.Join(l.Path(pdcli.DirProto), "app", "gadget.proto")
	contract := filepath.Join(l.Path(pdcli.DirProto), "app", "gadget_svc.g.proto")
	x.NoError(os.WriteFile(gadget, []byte(`edition = "2023";

package app;

import "app/payday/tenant.proto";
import "google/protobuf/timestamp.proto";
import "orm.proto";
import "payday.proto";

option features.field_presence = IMPLICIT;
option go_package = "github.com/lesomnus/payday/internal/apptest";

message Gadget {
  bytes id = 1 [(orm.field) = {type: TYPE_UUID, key: true, default: ""}];
  Tenant tenant = 2 [(orm.edge) = {immutable: true}];
  uint64 count = 8;
  google.protobuf.Timestamp date_updated = 13 [(orm.field) = {version: {}}];
  google.protobuf.Timestamp date_created = 15 [(orm.field) = {immutable: true, default: ""}];

  option (orm.message) = {rpc: {add: {}, get: {}, patch: {}, erase: {}}};
  option (payday.entity) = {domain: 99, erase: {hard: {}}};
}
`), 0o644))
	x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))
	x.FileExists(contract)

	was := contractsOf(t, l)

	for _, c := range []struct {
		desc string
		file string
		add  string

		// step is the one the run has to fail in, for the case to be the one
		// it says it is.
		step string
	}{
		{
			desc: "before any contract is written",
			file: filepath.Join(l.Path(pdcli.DirProto), "app", "robot.proto"),
			add:  "\nmessage Broken { Nowhere v = 1; }\n",
			step: "service contracts from the entities",
		},
		{
			desc: "with some of them merged",
			file: filepath.Join(l.Path(pdcli.DirExt), "app", "robot_svc.ext.proto"),
			add:  "\nservice RobotService {\n  rpc Get(RobotGetRequest) returns (Robot);\n}\n",
			step: "merging what payday and the app add to them",
		},
		{
			desc: "with every one of them written",
			file: filepath.Join(l.Path(pdcli.DirExt), "app", "robot_svc.ext.proto"),
			add:  "\nmessage Broken { Nowhere v = 1; }\n",
			step: "messages, servers, ent schema",
		},
	} {
		t.Run(c.desc, func(t *testing.T) {
			x := require.New(t)

			b, err := os.ReadFile(c.file)
			x.NoError(err)
			x.NoError(os.WriteFile(c.file, append(b[:len(b):len(b)], c.add...), 0o644))
			defer func() { x.NoError(os.WriteFile(c.file, b, 0o644)) }()

			err = pdcli.Gen{Layout: l}.Run(t.Context())
			x.ErrorContains(err, c.step)
			x.Equal(was, contractsOf(t, l))
		})
	}

	t.Run("and one that succeeds still takes out what is gone", func(t *testing.T) {
		x := require.New(t)

		// The contract put back imports this file, so one that was left for buf
		// to read would fail the run rather than only outlive it.
		x.NoError(os.Remove(gadget))
		x.NoError(pdcli.Gen{Layout: l}.Run(t.Context()))

		delete(was, contract)
		x.Equal(was, contractsOf(t, l))
	})
}

// contractsOf is every contract of the app, by its path.
func contractsOf(t *testing.T, l pdcli.Layout) map[string]string {
	t.Helper()

	vs := map[string]string{}
	require.NoError(t, filepath.WalkDir(l.Path(pdcli.DirProto), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, "_svc.g.proto") {
			return err
		}
		b, err := os.ReadFile(p)
		vs[p] = string(b)

		return err
	}))
	require.NotEmpty(t, vs)

	return vs
}

// TestAFailedGenerationLeavesTheTypeScript, which is taken away before it is
// written again as the contracts are.
func TestAFailedGenerationLeavesTheTypeScript(t *testing.T) {
	x := require.New(t)

	l := genApp(t)

	// A plugin that fails, where npm puts the real one.
	plugin := filepath.Join(l.Path(pdcli.DirTs), "node_modules", ".bin", "protoc-gen-es")
	x.NoError(os.MkdirAll(filepath.Dir(plugin), 0o755))
	x.NoError(os.WriteFile(plugin, []byte("#!/bin/sh\necho 'no such luck' >&2\nexit 1\n"), 0o755))

	at := filepath.Join(l.Path(pdcli.DirTsGen), "app", "robot_pb.ts")
	x.NoError(os.MkdirAll(filepath.Dir(at), 0o755))
	x.NoError(os.WriteFile(at, []byte("// the last run's\n"), 0o644))

	x.ErrorContains(pdcli.Gen{Layout: l}.Ts(t.Context()), "no such luck")

	b, err := os.ReadFile(at)
	x.NoError(err)
	x.Equal("// the last run's\n", string(b))
}
