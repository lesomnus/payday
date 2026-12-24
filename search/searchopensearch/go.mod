// A module of its own, so that what this adapter needs is in no go.mod but
// this one and in no binary that names no engine -- as `relation/relationspicedb`
// keeps SpiceDB's client. It needs nothing but the standard library and payday:
// OpenSearch is spoken to over its HTTP API, and no client library is imported.
// (otx is the log payday hands an engine it builds, a module payday requires.)
// An app that `go get`s it resolves the payday required below, or its own if
// newer; here, the replace and go.work build it against this checkout.
module github.com/lesomnus/payday/search/searchopensearch

go 1.27.0

require (
	github.com/lesomnus/otx v0.0.0-20261013182912-d2af55df512e
	github.com/lesomnus/payday v0.0.0-20261205203612-ab9964b4c9db
	github.com/stretchr/testify v1.12.1
)

require (
	filippo.io/age v1.3.2 // indirect
	filippo.io/hpke v0.4.0 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/fatih/color v1.19.0 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/goccy/go-yaml v1.19.2 // indirect
	github.com/gofrs/flock v0.13.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/lesomnus/flob v0.0.0-20261223155031-1de316a62b34 // indirect
	github.com/lesomnus/mkot v0.0.0-20261013182918-46d8b05a79b3 // indirect
	github.com/lesomnus/mkot/mkotx v0.0.0-20261013182918-46d8b05a79b3 // indirect
	github.com/lesomnus/mkot/pretty v0.0.0-20261013182918-46d8b05a79b3 // indirect
	github.com/lesomnus/otx/otxgrpc v0.0.0-20261013182912-d2af55df512e // indirect
	github.com/lesomnus/protobuf-patch v0.0.0-20260907061053-07bbf2b842da // indirect
	github.com/lesomnus/xli/cfg v0.1.4-0.20261123042429-3e6291b33598 // indirect
	github.com/lesomnus/z v0.0.0-20260531102454-3f1853bb4278 // indirect
	github.com/mattn/go-colorable v0.1.15 // indirect
	github.com/mattn/go-isatty v0.0.23 // indirect
	github.com/opencontainers/go-digest v1.0.0 // indirect
	github.com/protobuf-orm/protobuf-orm v0.0.0-20261202191731-2dc3819c8430 // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/contrib/bridges/otelslog v0.21.1 // indirect
	go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc v0.73.0 // indirect
	go.opentelemetry.io/otel v1.48.0 // indirect
	go.opentelemetry.io/otel/log v1.48.0 // indirect
	go.opentelemetry.io/otel/log/global v1.48.0 // indirect
	go.opentelemetry.io/otel/metric v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk/log v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk/metric v1.48.0 // indirect
	go.opentelemetry.io/otel/trace v1.48.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/term v0.49.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	golang.org/x/time v0.16.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261202194610-22e8acf14972 // indirect
	google.golang.org/grpc v1.85.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

replace github.com/lesomnus/payday => ../..
