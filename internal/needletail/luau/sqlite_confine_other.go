//go:build !linux

package luau

// confineSQLite is Linux only (Landlock, RLIMIT_DATA): elsewhere, development, the helper runs
// as it starts.
func confineSQLite() error { return nil }
