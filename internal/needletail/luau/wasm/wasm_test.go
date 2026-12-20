package wasm

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// SHA256 is luau.wasm's sum as build.sh printed it. Changing the module (shim.cpp, a Luau or
// wasi-sdk bump, a flag) means rebuilding it with build.sh and updating this pin in one commit.
const SHA256 = "eeda8ca77b6ed5b9785ec9098de7800b92eb2ce19c99918f8f2db98f9489aec6"

func TestModuleSHA256(t *testing.T) {
	sum := sha256.Sum256(Module)
	if got := hex.EncodeToString(sum[:]); got != SHA256 {
		t.Fatalf("luau.wasm sha256 = %s, pinned %s: rebuild with build.sh and update the pin together", got, SHA256)
	}
}
