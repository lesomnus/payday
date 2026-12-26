package cli

import (
	"context"

	"github.com/lesomnus/xli"

	"github.com/lesomnus/payday/audit"
	"github.com/lesomnus/payday/pdcmd/trailcmd"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/valid"

	"github.com/lesomnus/payday/internal/apptest/cmd"
	"github.com/lesomnus/payday/internal/apptest/server/pd"
)

// NewCmdTrail is `<app> trail`: the archive and the rows checked against
// what the trail says of them, and what a check found accepted.
//
// The commands are payday's and this is what they run on: the server this
// deployment's configuration builds, which serves nothing here. Who accepts is
// what `--by` says, until this app knows its operators and hands a `Who` over.
func NewCmdTrail(c *cmd.Config) *xli.Command {
	return trailcmd.New(trailcmd.Options{
		Open: func(ctx context.Context) (*trailcmd.Deployment, error) {
			s, err := cmd.Build(ctx, *c)
			if err != nil {
				return nil, err
			}
			if err := valid.Store(ctx, s.Db, s.Dialect, pd.App); err != nil {
				s.Close()
				return nil, err
			}

			return &trailcmd.Deployment{
				Store:  pd.TrailStore(s.Ent),
				Policy: s.Trail,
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
}
