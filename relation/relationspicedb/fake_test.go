package relationspicedb_test

import (
	"context"
	"io"
	"sync"

	v1 "github.com/authzed/authzed-go/proto/authzed/api/v1"
	"github.com/lesomnus/payday/pdid"
	"github.com/lesomnus/payday/relation"
	"google.golang.org/grpc"
)

const (
	tenantDomain pdid.Domain = 1
	holderDomain pdid.Domain = 3
	robotDomain  pdid.Domain = 7
	cellDomain   pdid.Domain = 10
)

// names is the guide's example app: holders in tenants, cells in tenants,
// robots in cells -- the same table the real-engine tests and the guide's
// schema are written in, with each row's parents as `pd gen` writes them: a
// robot's set, the cell, which is optional, then its tenant; the tenant for
// the rest.
func names() relation.Names { return relation.NewNames(guide()...) }

func guide() []relation.Name {
	return []relation.Name{
		{Entity: "app.Tenant", Type: "tenant", Domain: tenantDomain},
		{Entity: "app.Holder", Type: "holder", Domain: holderDomain, Edges: []relation.Edge{{Field: "tenant", Entity: "app.Tenant"}}, Parents: []string{"tenant"}, Subject: true},
		{Entity: "app.Cell", Type: "cell", Domain: cellDomain, Edges: []relation.Edge{{Field: "tenant", Entity: "app.Tenant"}}, Parents: []string{"tenant"}},
		{Entity: "app.Robot", Type: "robot", Domain: robotDomain, Edges: []relation.Edge{{Field: "tenant", Entity: "app.Tenant"}, {Field: "cell", Entity: "app.Cell"}}, Parents: []string{"cell", "tenant"}},
	}
}

// fake is a SpiceDB as far as the adapter asks one: it keeps every request it
// is sent and answers with what `check` and `lookup` say.
type fake struct {
	mu      sync.Mutex
	checks  []*v1.CheckBulkPermissionsRequest
	lookups []*v1.LookupResourcesRequest
	streams []*stream

	// check answers one item; nil answers every item no.
	check func(ctx context.Context, item *v1.CheckBulkPermissionsRequestItem) *v1.CheckBulkPermissionsPair
	// respond, when set, is the whole response, for answers of the wrong
	// shape.
	respond func(ctx context.Context, in *v1.CheckBulkPermissionsRequest) (*v1.CheckBulkPermissionsResponse, error)
	// lookup is what a LookupResources streams, by subject id.
	lookup func(in *v1.LookupResourcesRequest) []*v1.LookupResourcesResponse
	err    error
}

func (f *fake) CheckBulkPermissions(ctx context.Context, in *v1.CheckBulkPermissionsRequest, _ ...grpc.CallOption) (*v1.CheckBulkPermissionsResponse, error) {
	f.mu.Lock()
	f.checks = append(f.checks, in)
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	if f.respond != nil {
		return f.respond(ctx, in)
	}
	out := &v1.CheckBulkPermissionsResponse{}
	for _, v := range in.GetItems() {
		var p *v1.CheckBulkPermissionsPair
		if f.check != nil {
			p = f.check(ctx, v)
		}
		if p == nil {
			p = answer(v, false)
		}
		out.Pairs = append(out.Pairs, p)
	}
	return out, nil
}

func (f *fake) LookupResources(ctx context.Context, in *v1.LookupResourcesRequest, _ ...grpc.CallOption) (grpc.ServerStreamingClient[v1.LookupResourcesResponse], error) {
	f.mu.Lock()
	f.lookups = append(f.lookups, in)
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	// Outside the lock: a test's lookup may wait on another.
	var vs []*v1.LookupResourcesResponse
	if f.lookup != nil {
		vs = f.lookup(in)
	}
	s := &stream{ctx: ctx, vs: vs}
	f.mu.Lock()
	f.streams = append(f.streams, s)
	f.mu.Unlock()
	return s, nil
}

// answer is SpiceDB's pair for an item answered yes or no.
func answer(item *v1.CheckBulkPermissionsRequestItem, yes bool) *v1.CheckBulkPermissionsPair {
	p := v1.CheckPermissionResponse_PERMISSIONSHIP_NO_PERMISSION
	if yes {
		p = v1.CheckPermissionResponse_PERMISSIONSHIP_HAS_PERMISSION
	}
	return &v1.CheckBulkPermissionsPair{Request: item, Response: &v1.CheckBulkPermissionsPair_Item{Item: &v1.CheckBulkPermissionsResponseItem{Permissionship: p}}}
}

// stream is a LookupResources stream that answers `vs` in order and then
// io.EOF, and counts what it was asked for.
type stream struct {
	grpc.ClientStream
	ctx  context.Context
	vs   []*v1.LookupResourcesResponse
	recv int
}

func (s *stream) Recv() (*v1.LookupResourcesResponse, error) {
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	if s.recv >= len(s.vs) {
		return nil, io.EOF
	}
	s.recv++
	return s.vs[s.recv-1], nil
}

func (s *stream) Context() context.Context { return s.ctx }

func found(ids ...string) []*v1.LookupResourcesResponse {
	out := []*v1.LookupResourcesResponse{}
	for _, v := range ids {
		out = append(out, &v1.LookupResourcesResponse{ResourceObjectId: v, Permissionship: v1.LookupPermissionship_LOOKUP_PERMISSIONSHIP_HAS_PERMISSION})
	}
	return out
}
