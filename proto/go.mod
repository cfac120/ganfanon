module github.com/cfac120/ganfanon/proto

go 1.26.3

require (
	buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate v0.0.0-00010101000000-000000000000
	google.golang.org/grpc v1.82.1
	google.golang.org/protobuf v1.36.11
)

require (
	go.opentelemetry.io/otel v1.44.0 // indirect
	golang.org/x/net v0.56.0 // indirect
	golang.org/x/sys v0.46.0 // indirect
	golang.org/x/text v0.38.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260414002931-afd174a4e478 // indirect
)

replace buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate => ./gen/go/buf/validate
