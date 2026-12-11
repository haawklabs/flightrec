module github.com/haawklabs/flightrec/grpcflightrec

go 1.26.0

require (
	github.com/haawklabs/flightrec v0.9.0
	google.golang.org/grpc v1.83.2
	google.golang.org/protobuf v1.36.11
)

require (
	golang.org/x/net v0.64.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260526163538-3dc84a4a5aaa // indirect
)

// Published before this module path; cannot be installed.
retract [v0.0.0, v0.4.1]

replace github.com/haawklabs/flightrec => ../
