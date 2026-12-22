//go:build linux

package jail

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// ABI is the kernel's Landlock ABI version (1 and up), or an error saying why there is none: a
// kernel before 5.13 (ENOSYS), or one built without it or booted without it in its LSM list
// (EOPNOTSUPP). It needs no privilege.
func ABI() (int, error) {
	v, _, e := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	switch {
	case e == unix.ENOSYS:
		return 0, errors.New("the kernel has no Landlock (before 5.13)")
	case e == unix.EOPNOTSUPP:
		return 0, errors.New("Landlock is not enabled in this kernel (CONFIG_SECURITY_LANDLOCK, lsm=)")
	case e != 0:
		return 0, fmt.Errorf("landlock_create_ruleset: %w", e)
	case int(v) < 1:
		return 0, fmt.Errorf("landlock ABI %d", int(v))
	}
	return int(v), nil
}

// Restrict confines the calling thread, and what it executes from now on, to rules: a ruleset
// handling every right the ABI knows, one path-beneath rule per existing path (a missing
// Required one is an error), no_new_privs, then landlock_restrict_self. noNet also handles TCP
// connect and bind with no port allowed (ABI 4: refused below it) and, from ABI 6, scopes
// abstract unix sockets and signals to the domain (no signal to a process outside it). Landlock
// and no_new_privs are per thread: the caller locks its goroutine to the thread and execs from it.
func Restrict(rules []Rule, abi int, noNet bool) error {
	fd, err := ruleset(rules, abi, noNet, true)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("prctl(PR_SET_NO_NEW_PRIVS): %w", err)
	}
	if _, _, e := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(fd), 0, 0); e != 0 {
		return fmt.Errorf("landlock_restrict_self: %w", e)
	}
	return nil
}

// RestrictProcess is Restrict for every thread of the calling process at once (and those it
// starts later, which inherit it), for a process that confines itself and execs nothing: the
// binary is built without cgo, so syscall.AllThreadsSyscall can. Signals are not scoped: on a
// kernel without Landlock's erratum 2 a thread restricted first could not signal the others
// still to be (AllThreadsSyscall signals each), and such a process signals no one.
func RestrictProcess(rules []Rule, abi int, noNet bool) error {
	fd, err := ruleset(rules, abi, noNet, false)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if _, _, e := syscall.AllThreadsSyscall(syscall.SYS_PRCTL, unix.PR_SET_NO_NEW_PRIVS, 1, 0); e != 0 {
		if e == syscall.ENOTSUP { // what AllThreadsSyscall answers in a binary linked with cgo
			return fmt.Errorf("this binary links cgo, so it cannot confine every thread: build it with CGO_ENABLED=0")
		}
		return fmt.Errorf("prctl(PR_SET_NO_NEW_PRIVS): %w", e)
	}
	if _, _, e := syscall.AllThreadsSyscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(fd), 0, 0); e != 0 {
		return fmt.Errorf("landlock_restrict_self: %w", e)
	}
	return nil
}

// ruleset is a Landlock ruleset with rules (a file descriptor the caller closes); noNet with
// signals scopes signals too (ABI 6).
func ruleset(rules []Rule, abi int, noNet, signals bool) (int, error) {
	attr := unix.LandlockRulesetAttr{Handled_access_fs: Handled(abi)}
	if noNet {
		if abi < TaintedABI {
			return 0, fmt.Errorf("landlock ABI %d cannot deny the network (ABI %d)", abi, TaintedABI)
		}
		attr.Handled_access_net = unix.LANDLOCK_ACCESS_NET_BIND_TCP | unix.LANDLOCK_ACCESS_NET_CONNECT_TCP
		if abi >= 6 {
			attr.Scoped = unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET
			if signals {
				attr.Scoped |= unix.LANDLOCK_SCOPE_SIGNAL
			}
		}
	}
	fd, _, e := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0)
	runtime.KeepAlive(&attr)
	if e != 0 {
		return 0, fmt.Errorf("landlock_create_ruleset: %w", e)
	}
	for _, r := range rules {
		if err := addRule(int(fd), r, abi); err != nil {
			unix.Close(int(fd))
			return 0, err
		}
	}
	return int(fd), nil
}

// addRule adds r beneath its path, opened O_PATH (system paths may be symlinks: /lib64,
// /etc/localtime; the rule binds what they resolve to).
func addRule(ruleset int, r Rule, abi int) error {
	flags := unix.O_PATH | unix.O_CLOEXEC
	if r.NoFollow {
		flags |= unix.O_NOFOLLOW
	}
	pfd, err := unix.Open(r.Path, flags, 0)
	if err != nil {
		if !r.Required && (errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR)) {
			return nil
		}
		return &os.PathError{Op: "open", Path: r.Path, Err: err}
	}
	defer unix.Close(pfd)
	var st unix.Stat_t
	if err := unix.Fstat(pfd, &st); err != nil {
		return &os.PathError{Op: "stat", Path: r.Path, Err: err}
	}
	dir := st.Mode&unix.S_IFMT == unix.S_IFDIR
	if r.Required && !dir {
		return fmt.Errorf("%s is not a directory", r.Path)
	}
	access := r.Grant(abi, dir)
	if access == 0 {
		return nil
	}
	pb := unix.LandlockPathBeneathAttr{Allowed_access: access, Parent_fd: int32(pfd)}
	_, _, e := unix.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(ruleset), unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&pb)), 0, 0, 0)
	runtime.KeepAlive(&pb)
	if e != 0 {
		return fmt.Errorf("landlock_add_rule %s: %w", r.Path, e)
	}
	return nil
}

// Main is `needletail jail --home H [--shared S]… -- <path> <argv…>`: on its own thread it makes
// the commands' temporary directory if it is missing (TmpDir, as the command's user), restricts
// itself to spec's rules and execs path with argv and its own environment. It returns only when
// that fails: ExitJail (nothing ran) or ExitExec.
func Main(args []string, stderr io.Writer) int {
	spec, path, argv, err := parse(args)
	if err != nil {
		fmt.Fprintf(stderr, "needletail jail: %v\n", err)
		return ExitJail
	}
	runtime.LockOSThread() // never unlocked: the thread execs or the process exits
	abi, err := ABI()
	if err != nil {
		fmt.Fprintf(stderr, "needletail jail: %v\n", err)
		return ExitJail
	}
	if spec.ReadOnlyHome && abi < TaintedABI {
		fmt.Fprintf(stderr, "needletail jail: a tainted command requires Landlock ABI %d or newer (truncation and TCP denied)\n", TaintedABI)
		return ExitJail
	}
	// best effort: the runtime makes it at boot; a command may have removed it since
	if err := os.Mkdir(filepath.Join(spec.Home, TmpDir), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		fmt.Fprintf(stderr, "needletail jail: %v\n", err)
	}
	if err := Restrict(spec.Rules(), abi, spec.ReadOnlyHome); err != nil {
		fmt.Fprintf(stderr, "needletail jail: %v\n", err)
		return ExitJail
	}
	err = syscall.Exec(path, argv, os.Environ())
	fmt.Fprintf(stderr, "needletail jail: exec %s: %v\n", path, err)
	return ExitExec
}
