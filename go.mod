module github.com/xogtatech/artio-connector-mongodb

go 1.25.0

// Builds use a Go whose standard library has the fixes govulncheck knows of;
// the go line above is only the oldest that can compile this.
toolchain go1.26.11

require github.com/xogtatech/artio-connect v1.0.0

require (
	github.com/klauspost/compress v1.20.3 // indirect
	github.com/xdg-go/scram v1.4.0 // indirect
	github.com/xdg-go/stringprep v1.0.4 // indirect
	github.com/youmark/pkcs8 v0.0.0-20240726163527-a2c0da244d78 // indirect
	go.mongodb.org/mongo-driver/v2 v2.10.1
	golang.org/x/crypto v0.54.0 // indirect
	golang.org/x/sync v0.22.0 // indirect
	golang.org/x/text v0.41.0 // indirect
)
