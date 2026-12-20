// Package version holds the module version, overridden at build time with
// -ldflags "-X github.com/charlesqing/linux-mcp-toolkit/internal/version.PackageVersion=x.y.z".
package version

// PackageVersion mirrors the retired PyPI package version the Go port was
// based on; 1.0.16+ marks the Go lineage.
var PackageVersion = "1.1.0"
