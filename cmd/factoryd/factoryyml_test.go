package main

import (
	"testing"
)

// TestFactoryYMLContentLayout pins the byte layout quickstart and
// `doctor -fix` write: the verify_command line first (when non-empty), then
// the commented gates example.
func TestFactoryYMLContentLayout(t *testing.T) {
	t.Parallel()
	const commentedGateDefaults = "# gates:\n" +
		"#   - id: lint\n" +
		"#     command: \"golangci-lint run ./...\"\n"
	if got, want := factoryYMLContent("go test ./..."), "verify_command: \"go test ./...\"\n"+commentedGateDefaults; got != want {
		t.Errorf("factoryYMLContent = %q, want %q", got, want)
	}
	if got, want := factoryYMLContent(""), commentedGateDefaults; got != want {
		t.Errorf("factoryYMLContent with no verify command = %q, want %q", got, want)
	}
}
