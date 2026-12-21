package luau

import (
	"github.com/camfinc/stormo/internal/needletail/jail"
	"golang.org/x/sys/unix"
)

// confineSQLite confines the helper before it reads anything: no path on disk and no network
// (Landlock, every thread), and its memory capped (RLIMIT_DATA counts the private writable
// mappings Go's heap and SQLite's allocator use). Without Landlock (an old kernel: the agent's
// commands are not confined either, and the runtime said so at boot) the helper still runs: it
// holds no secret and reads only what it was handed.
func confineSQLite() error {
	lim := unix.Rlimit{Cur: sqliteMemory, Max: sqliteMemory}
	if err := unix.Setrlimit(unix.RLIMIT_DATA, &lim); err != nil {
		return err
	}
	abi, err := jail.ABI()
	if err != nil {
		return nil
	}
	return jail.RestrictProcess(nil, abi, abi >= jail.TaintedABI)
}
