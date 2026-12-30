// The app payday is tried against. It is a module of its own because it is an
// app: the ent client, the servers and the wall are generated into it, and what
// it needs to build them is not what payday asks of whoever requires it.
module github.com/lesomnus/payday/internal/apptest

go 1.27.0

require (
	ariga.io/atlas v1.3.0
	filippo.io/age v1.3.2
	github.com/authzed/authzed-go v1.11.0
	github.com/goccy/go-yaml v1.19.2
	github.com/lesomnus/flob v0.0.0-20261223155031-1de316a62b34
	github.com/lesomnus/grpc-dgram v0.0.0-20261225001705-011355bfb7cf
	github.com/lesomnus/mkot/otlp v0.0.0-20261013182918-46d8b05a79b3
	github.com/lesomnus/otx v0.0.0-20261013182912-d2af55df512e
	github.com/lesomnus/otx/otxgrpc v0.0.0-20261013182912-d2af55df512e
	github.com/lesomnus/payday v0.0.0-20261205203612-ab9964b4c9db
	github.com/lesomnus/payday/relation/relationspicedb v0.0.0-00010101000000-000000000000
	github.com/lesomnus/payday/search/searchopensearch v0.0.0-00010101000000-000000000000
	github.com/lesomnus/protobuf-patch v0.1.0
	github.com/lesomnus/xli v0.0.0-20261009121920-4ce270c7448c
	github.com/lesomnus/xli/cfg v0.1.4-0.20261123042429-3e6291b33598
	github.com/lesomnus/z v0.0.0-20260531102454-3f1853bb4278
	github.com/nats-io/nats-server/v2 v2.15.3
	github.com/ncruces/go-sqlite3 v0.39.0
	github.com/protobuf-orm/ent v0.0.0-20261203085750-c79547f25d0a
	github.com/protobuf-orm/protobuf-orm v0.0.0-20261202191731-2dc3819c8430
	github.com/protobuf-orm/protoc-gen-orm-ent/runtime v0.0.0-20261214031950-348288ed9ecf
	github.com/stretchr/testify v1.12.1
	go.opentelemetry.io/otel/trace v1.48.0
	go.opentelemetry.io/proto/otlp v1.11.0
	golang.org/x/text v0.45.0
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261202194610-22e8acf14972
	google.golang.org/grpc v1.85.0
	google.golang.org/protobuf v1.36.12
)

require (
	buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go v1.36.11-20260415201107-50325440f8f2.1 // indirect
	cel.dev/cel-go v0.33.4 // indirect
	cel.dev/expr v0.26.0 // indirect
	connectrpc.com/connect/v2 v2.0.0 // indirect
	connectrpc.com/cors v0.1.0 // indirect
	connectrpc.com/vanguard v0.6.0 // indirect
	filippo.io/hpke v0.4.0 // indirect
	github.com/agext/levenshtein v1.2.3 // indirect
	github.com/antithesishq/antithesis-sdk-go v0.9.0-default-no-op // indirect
	github.com/antlr4-go/antlr/v4 v4.13.1 // indirect
	github.com/apparentlymart/go-textseg/v15 v15.0.0 // indirect
	github.com/apparentlymart/go-textseg/v17 v17.0.1 // indirect
	github.com/bmatcuk/doublestar v1.3.4 // indirect
	github.com/cenkalti/backoff/v5 v5.0.3 // indirect
	github.com/cenkalti/backoff/v7 v7.0.3 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/coreos/go-oidc/v3 v3.20.0 // indirect
	github.com/envoyproxy/protoc-gen-validate v1.3.3 // indirect
	github.com/fatih/color v1.19.0 // indirect
	github.com/go-jose/go-jose/v4 v4.1.9 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/go-openapi/inflect v1.0.0 // indirect
	github.com/gofrs/flock v0.13.0 // indirect
	github.com/google/go-cmp v0.7.0 // indirect
	github.com/google/go-tpm v0.9.8 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/grpc-ecosystem/grpc-gateway/v2 v2.30.0 // indirect
	github.com/hashicorp/hcl/v2 v2.24.0 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/pgx/v5 v5.10.0 // indirect
	github.com/jackc/puddle/v2 v2.2.2 // indirect
	github.com/klauspost/compress v1.20.4 // indirect
	github.com/lesomnus/mkot v0.0.0-20261013182918-46d8b05a79b3 // indirect
	github.com/lesomnus/mkot/mkotx v0.0.0-20261013182918-46d8b05a79b3 // indirect
	github.com/lesomnus/mkot/pretty v0.0.0-20261013182918-46d8b05a79b3 // indirect
	github.com/lesomnus/pwr v0.0.0-20261015171245-2ec220d490d1 // indirect
	github.com/lesomnus/pwr/cel v0.0.0-20261015172325-de464a5ef1fa // indirect
	github.com/lesomnus/sqlite3-wasm v0.0.0-20260907051834-c375b662b25b // indirect
	github.com/mattn/go-colorable v0.1.15 // indirect
	github.com/mattn/go-isatty v0.0.23 // indirect
	github.com/minio/highwayhash v1.0.4 // indirect
	github.com/mitchellh/go-wordwrap v1.0.1 // indirect
	github.com/nats-io/jwt/v2 v2.8.3 // indirect
	github.com/nats-io/nats.go v1.56.0 // indirect
	github.com/nats-io/nkeys v0.5.1 // indirect
	github.com/nats-io/nuid v1.0.1 // indirect
	github.com/ncruces/go-sqlite3-wasm/v6 v6.8.35500 // indirect
	github.com/ncruces/julianday v1.0.0 // indirect
	github.com/opencontainers/go-digest v1.0.0 // indirect
	github.com/planetscale/vtprotobuf v0.6.1-0.20240319094008-0393e58bdf10 // indirect
	github.com/protobuf-orm/protoc-gen-orm-go v0.0.0-20261202191629-165acd237828 // indirect
	github.com/rivo/uniseg v0.4.7 // indirect
	github.com/transparency-dev/merkle v0.0.2 // indirect
	github.com/zclconf/go-cty v1.19.0 // indirect
	github.com/zclconf/go-cty-yaml v1.2.0 // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/contrib/bridges/otelslog v0.21.1 // indirect
	go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc v0.73.0 // indirect
	go.opentelemetry.io/otel v1.48.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc v0.23.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp v0.24.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc v1.47.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp v1.47.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlptrace v1.47.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc v1.47.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp v1.47.0 // indirect
	go.opentelemetry.io/otel/log v1.48.0 // indirect
	go.opentelemetry.io/otel/log/global v1.48.0 // indirect
	go.opentelemetry.io/otel/metric v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk/log v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk/metric v1.48.0 // indirect
	go.opentelemetry.io/proto/slim/otlp v1.11.1 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/crypto v0.62.0 // indirect
	golang.org/x/exp v0.0.0-20261221221335-b60be12c2001 // indirect
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/oauth2 v0.38.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/term v0.49.0 // indirect
	golang.org/x/time v0.16.0 // indirect
	golang.org/x/tools v0.54.0 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20260928230214-8a89bd6388cc // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)

tool (
	github.com/protobuf-orm/ent/cmd/ent
	github.com/protobuf-orm/protoc-gen-orm-go
)

// The payday it is tried against is the checkout it sits in, and no release of
// it: go.work says so for a build at the root, and this says it for this
// go.mod alone -- which is what `go mod tidy`, Renovate and a vulnerability
// scanner read. Without it, this file named the payday of 1 September and the
// otel and x/net versions that one needed, which only the workspace overrode.
replace github.com/lesomnus/payday => ../..

// And the SpiceDB adapter is the one beside it, for the same reason: the app
// is where the adapter is tried under a whole served stack
// (cmd/spicedb_test.go), and what is tried is this checkout's. Only tests
// import it, so SpiceDB's client is in this go.mod and in no binary the app
// builds -- not the server, not the sandbox's wasm.
replace github.com/lesomnus/payday/relation/relationspicedb => ../../relation/relationspicedb

// And the OpenSearch adapter, for the same reason, though not only for tests:
// the app's process links it (cli/opensearch.go), so that a deployment can name
// it, and the app is where it is tried under a whole served stack
// (cmd/opensearch_test.go). The sandbox's wasm does not link it.
replace github.com/lesomnus/payday/search/searchopensearch => ../../search/searchopensearch
