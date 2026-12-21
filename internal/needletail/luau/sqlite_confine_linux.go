package luau

import (
	"fmt"

	"github.com/camfinc/stormo/internal/needletail/jail"
	"golang.org/x/sys/unix"
)

// confineSQLite confines the helper before it reads anything: no path on disk and no TCP
// (Landlock, every thread), and its memory capped (RLIMIT_DATA counts the private writable
// mappings Go's heap and SQLite's allocator use). A kernel whose Landlock cannot deny both
// (none, or an ABI under jail.TaintedABI) gets no helper: sqlite.query is then unavailable,
// never unconfined.
func confineSQLite() error {
	lim := unix.Rlimit{Cur: sqliteMemory, Max: sqliteMemory}
	if err := unix.Setrlimit(unix.RLIMIT_DATA, &lim); err != nil {
		return err
	}
	abi, err := jail.ABI()
	if err != nil {
		return fmt.Errorf("landlock is not available (%v)", err)
	}
	if abi < jail.TaintedABI {
		return fmt.Errorf("landlock ABI %d cannot deny the network (ABI %d)", abi, jail.TaintedABI)
	}
	return jail.RestrictProcess(nil, abi, true)
}
