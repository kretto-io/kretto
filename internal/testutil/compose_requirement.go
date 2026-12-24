//go:build integration && enterprise

package testutil

// The compose package is needed by the enterprise overlay test infrastructure
// (internal/testutil/enterprise_integration.go in the private repository), while the module graph
// always comes from the OSS repository: nobody imports it in OSS, so a plain `go mod tidy` drops
// the requirement and the ENT `make test-integration` fails to build
// (`no required module provides package …/modules/compose`).
//
// This anchor file pins the requirement: `go mod tidy` counts the imports of every module file
// regardless of build tags, while the file stays out of the regular (untagged) build.
import _ "github.com/testcontainers/testcontainers-go/modules/compose"
