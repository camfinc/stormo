//go:build !linux

package luau

// confineSQLite is Linux only (Landlock, RLIMIT_DATA): elsewhere (development: the runtime is
// deployed on Linux) the helper runs as it starts, unconfined.
func confineSQLite() error { return nil }
