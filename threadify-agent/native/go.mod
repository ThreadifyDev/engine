module github.com/ThreadifyDev/engine/threadify-agent/native

go 1.25

require (
	github.com/go-jose/go-jose/v4 v4.1.9
	github.com/golang-jwt/jwt/v5 v5.3.1
	github.com/google/uuid v1.6.0
	github.com/usefused/harnest/sdk/go v0.0.0
	github.com/vektah/gqlparser/v2 v2.5.64
	gopkg.in/yaml.v3 v3.0.1
)

// harnest units sync supplies the SDK from the pinned runtime wheel.
replace github.com/usefused/harnest/sdk/go => ../.harnest/sdk/go
