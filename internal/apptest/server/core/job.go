package core

import (
	"context"

	app "github.com/lesomnus/payday/internal/apptest"
)

type coreJob struct {
	Core
	app.JobServiceServer
}

func (s Core) Job() app.JobServiceServer {
	return coreJob{s, s.Next().Job()}
}

// Apply answers the job named, through the wall (`job_svc.ext.proto`). It is
// an RPC of this app's own that is called what a general write is.
func (s coreJob) Apply(ctx context.Context, req *app.JobRef) (*app.Job, error) {
	return s.Next().Job().Get(ctx, app.JobGetRequest_builder{Ref: req}.Build())
}
