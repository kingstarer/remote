// Command remote is the client CLI: it runs on the controlling host and drives a
// remoted daemon over the LAN. Verb names follow the familiar ls/cat/grep/run shape.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"remote/internal/client"
	"remote/internal/proto"
)

// newFlags returns a flag set that reports errors to stderr and exits on misuse.
func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	fs.SetOutput(os.Stderr)
	return fs
}

// parseArgs parses flags wherever they appear, not only before the first
// positional argument: Go's flag package stops at the first non-flag token, so
// `remote bytes <path> --from 0 --hex` would silently ignore both flags.
func parseArgs(fs *flag.FlagSet, args []string) {
	_ = fs.Parse(reorderArgs(fs, args))
}

// reorderArgs hoists the flags this command actually defines ahead of the
// positional arguments. Only known flag names are hoisted, so a positional
// value that merely starts with "-" (a search pattern like "-D", say) is left
// alone; "--" still terminates flag parsing as usual.
func reorderArgs(fs *flag.FlagSet, args []string) []string {
	var flags, rest []string
	terminated := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			terminated = true
			rest = append(rest, args[i+1:]...)
			break
		}
		name := strings.TrimLeft(a, "-")
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			name = name[:eq]
		}
		if len(a) > 1 && a[0] == '-' && name != "" {
			if f := fs.Lookup(name); f != nil {
				flags = append(flags, a)
				if _, isBool := f.Value.(interface{ IsBoolFlag() bool }); !isBool &&
					!strings.Contains(a, "=") && i+1 < len(args) {
					i++ // the next token is this flag's value
					flags = append(flags, args[i])
				}
				continue
			}
		}
		rest = append(rest, a)
	}
	if terminated {
		// Keep the terminator so everything after it stays positional.
		return append(append(flags, "--"), rest...)
	}
	return append(flags, rest...)
}

// exitTokenExpired is a distinct code so a caller (or an agent) can tell the
// "just re-login" case apart from a real failure.
const exitTokenExpired = 42

func main() {
	// --server may come before the verb (that is how the remote<name> wrapper
	// scripts pin a machine) or after it, so strip it from the whole argv first
	// and only then decide what the verb is.
	argv := takeServerFlag(os.Args[1:])
	if len(argv) < 1 {
		usage()
		os.Exit(2)
	}
	if err := checkGitBashRewrite(argv); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(2)
	}
	refreshWrappers(selectedServer)
	cmd, args := argv[0], argv[1:]
	err := retryAfterRelogin(cmd, func() error { return dispatch(cmd, args) }, relogin,
		func(note string) { fmt.Fprintln(os.Stderr, note) })
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		if errors.Is(err, client.ErrTokenExpired) {
			os.Exit(exitTokenExpired)
		}
		os.Exit(1)
	}
}

// dispatch runs one verb.
func dispatch(cmd string, args []string) error {
	var err error
	switch cmd {
	case "login":
		err = cmdLogin(args)
	case "keygen":
		err = cmdKeygen(args)
	case "logout":
		err = cmdLogout(args)
	case "use":
		err = cmdUse(args)
	case "server":
		err = cmdServer(args)
	case "ping":
		err = cmdPing(args)
	case "run":
		err = cmdRun(args)
	case "wait":
		err = cmdWait(args)
	case "job":
		err = cmdJob(args)
	case "jobkill":
		err = cmdJobKill(args)
	case "jobs":
		err = cmdJobs(args)
	case "ls":
		err = cmdLs(args)
	case "cat":
		err = cmdCat(args)
	case "head":
		err = cmdHead(args)
	case "tail":
		err = cmdTail(args)
	case "lines":
		err = cmdLines(args)
	case "grep":
		err = cmdGrep(args)
	case "bytes":
		err = cmdBytes(args)
	case "edit":
		err = cmdEdit(args)
	case "insert":
		err = cmdLineEdit(proto.LineOpInsert, args)
	case "delline":
		err = cmdLineEdit(proto.LineOpDelete, args)
	case "replline":
		err = cmdLineEdit(proto.LineOpReplace, args)
	case "append":
		err = cmdLineEdit(proto.LineOpAppend, args)
	case "push":
		err = cmdPush(args)
	case "pull":
		err = cmdPull(args)
	case "lock":
		err = cmdLock(args)
	case "unlock":
		err = cmdUnlock(args)
	case "renew":
		err = cmdRenew(args)
	case "locks":
		err = cmdLocks(args)
	case "checkout":
		err = cmdCheckout(args)
	case "checkin":
		err = cmdCheckin(args)
	case "shot":
		err = cmdShot(args)
	case "grab":
		err = cmdGrab(args)
	case "version", "-v", "--version":
		fmt.Println(proto.VersionLine("remote"))
	case "help", "-h", "--help":
		usage()
	default:
		// A mistyped verb used to dump the whole help page, burying the one line
		// that says what went wrong.
		fmt.Fprintf(os.Stderr, "unknown command %q — run `remote help` for the full list\n", cmd)
		os.Exit(2)
	}
	return err
}

func usage() {
	fmt.Fprintln(os.Stderr, `remote — drive a remoted host over the LAN

⚠ 高风险工具 / HIGH-RISK: 为团队共享 AI agent 的便捷协作而设计,安全性考虑极少。
  明文传输;密钥即全部权限;远程命令执行入口,密钥泄露 = 被控机沦陷。
  仅限可信局域网、你完全掌控的机器;勿暴露公网。使用者自负后果。

Servers (one profile per machine — each keeps its OWN identity key, so a
machine compromised at one site cannot impersonate this hub at another).
There is NO default server: every command must say which machine it is for,
so adding a second one can never silently retarget commands meant for the first.
  remote server add <name> --addr <host:port> [--host N] [--cwd D]
  remote server ls | rm <name>
  remote server shortcut <name> [--cwd D]
                                      # writes remote<name> and remote<name>.cmd
                                      # wrappers: the machine is in the command
                                      # name, so nothing is left implicit.
                                      # --cwd bakes in the base dir for short paths
  remote --server <name> <verb> ...   # or REMOTE_SERVER=<name>

Paths: a short path (go.mod, src\a.go) is resolved against the base dir —
REMOTE_CWD if the wrapper sets one, else the profile's --cwd. With no base dir
set, a short path is an error rather than something the daemon resolves against
whatever directory it was started in.

Setup (public-key auth — like ssh, nothing secret ever leaves this machine):
  remote --server <name> keygen       # create this server's identity key; prints
                                      #   the public key + local IP/MAC to enroll
  (operator, on the target machine)   # remoted client add --name <n> --ip <ip>
                                      #   --mac <mac> --pubkey <the key above>
  (then just use it)                  # the first command logs in with the identity key;
                                      #   expired or refused sessions are renewed the same way

Setup (legacy shared-key auth):
  remote use --addr <host:port> --host <expected-hostname> [--cwd D:\proj]   # save non-secret defaults
  REMOTE_KEY=<sharedKey> remote login --save                 # cache session; later calls need no env
    (or, ephemeral)  export REMOTE_SESSION=$(REMOTE_KEY=... remote login | sed -n 's/^REMOTE_SESSION=//p')

Verbs:
  remote ping
  remote run '<cmd>' [--cwd D:\x] [--timeout 600|10m] [--async] [--json]
  remote run --file cmd.ps1        # command from a local file: zero shell escaping (or --stdin)
  remote wait <jobId>            # stream an async job to completion
  remote job <jobId> | jobkill <jobId>
  remote jobs [--all] [--mine]     # what is running now: async jobs and sync runs, with start time
  remote ls [<path>] [--glob *.log] [--max N] [--names-only]
                                         # bare ls lists the base dir
  remote cat <path>
  remote head <path> [-n N]                # first N lines (default 10)
  remote tail <path> [-n N]                # last N lines
  remote lines <path> --from A [--to B]    # lines A..B, 1-based inclusive, numbered
                                           # head/tail/lines --no-total: UTF-8 logs over 16MB, total not reported
  remote grep <pattern> <path> [--recurse] [-i] [--glob *.go] [--max-hits N]
                                           # GBK/ANSI files are decoded and
                                           # searched; --no-gbk disables that,
                                           # --max-size 5m skips big files
  remote bytes <path> --from N [--len N] [--hex]   # byte range, 0-based
  remote edit <path> <old> <new> [--all] [--gbk]
                                           # byte-level replace; --gbk encodes
                                           # <old>/<new> as ANSI/GBK first so a
                                           # GBK file can be edited in place
  remote insert   <path> --after N | --before N  (<text> | --file f | --stdin)
  remote delline  <path> --from A [--to B]
  remote replline <path> --from A [--to B]       (<text> | --file f | --stdin)
  remote append   <path> [--create]              (<text> | --file f | --stdin)
                                           # line-addressed, byte-spliced edits:
                                           # untouched lines keep their exact
                                           # terminator, inserted lines adopt the
                                           # neighbouring one (CRLF stays CRLF).
                                           # Use these instead of a shell rewrite,
                                           # which normalises the whole file.
  remote push <local> <remote> | pull <remote> <local>
  remote checkout <remote> <local> [--ttl 10m] [--reason <why>]   # lock + pull + baseline
  remote checkin  <local> <remote>               # commit (baseline-verified) + unlock
  remote lock <path...> [--ttl 10m] [--hard] [--reason <why>]
  remote unlock <path...> | renew <path...> [--ttl 10m]
  remote locks [--mine] [--path <p>] [--json]    # who holds what, and why
  remote shot [<out.png>] [--primary]
  remote grab [<out.png>]        # clipboard: text/files/image
  remote logout

作者: 皇家救星 (kingstarer)`)
}

// ---- session/addr plumbing ----

// selectedServer names the profile every command works against. It is taken once
// from a global --server or REMOTE_SERVER, so no per-command flag set has to
// declare it and a remote<name> wrapper script can pin one machine without the
// caller ever typing it.
var selectedServer = os.Getenv("REMOTE_SERVER")

// takeServerFlag pulls a global --server out of the arguments wherever it
// appears and hands the rest to the command. Scanning stops at --, which is the
// caller saying everything after it is positional.
func takeServerFlag(args []string) []string {
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return append(rest, args[i:]...)
		}
		switch {
		case a == "--server" && i+1 < len(args):
			selectedServer = args[i+1]
			i++
		case strings.HasPrefix(a, "--server="):
			selectedServer = a[len("--server="):]
		default:
			rest = append(rest, a)
		}
	}
	return rest
}

// cmdServer manages the profile list: which machines this hub knows, which one
// is the default, and the wrapper scripts that pin one without --server.
func cmdServer(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: remote server <add|ls|rm|shortcut> ...")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "ls", "list":
		return serverList()
	case "add":
		return serverAdd(rest)
	case "rm", "remove":
		if len(rest) < 1 {
			return fmt.Errorf("usage: remote server rm <name>")
		}
		return serverRemove(rest[0])
	case "shortcut":
		return serverShortcut(rest)
	}
	return fmt.Errorf("unknown server subcommand %q (add|ls|rm|shortcut)", sub)
}

// serverHeader and serverRow render `remote server ls`. CWD is in the table
// because the base dir is the setting most easily wrong and, until it was
// shown, the only way to notice a bad one was to run a command and see where it
// landed.
func serverHeader() string {
	return fmt.Sprintf("%-14s %-22s %-18s %-24s %-6s %s", "NAME", "ADDR", "HOST", "CWD", "CRED", "IDENTITY KEY")
}

func serverRow(name string, s client.Server, keyPath string, hasKey bool) string {
	cred := "no key"
	if hasKey {
		cred = "key"
	}
	cwd := s.Cwd
	if cwd == "" {
		cwd = "(none)"
	}
	return fmt.Sprintf("%-14s %-22s %-18s %-24s %-6s %s", name, s.Addr, s.Hostname, cwd, cred, keyPath)
}

func serverList() error {
	cfg := client.LoadConfig()
	if len(cfg.Servers) == 0 {
		fmt.Fprintln(os.Stderr, "no servers configured; add one with `remote server add <name> --addr <host:port>`")
		return nil
	}
	names := make([]string, 0, len(cfg.Servers))
	for n := range cfg.Servers {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Println(serverHeader())
	for _, n := range names {
		keyPath := cfg.IdentityPath(n)
		_, err := os.Stat(keyPath)
		fmt.Println(serverRow(n, cfg.Servers[n], keyPath, err == nil))
	}
	fmt.Fprintln(os.Stderr, "every command must name one: --server <name>, REMOTE_SERVER, or the remote<name> shortcut")
	fmt.Fprintln(os.Stderr, "CWD is the base dir short remote paths expand against; (none) means short paths are refused")
	return nil
}

func serverAdd(args []string) error {
	fs := newFlags("server add")
	addr := fs.String("addr", "", "server host:port")
	host := fs.String("host", "", "expected server hostname")
	cwd := fs.String("cwd", "", "default working dir for run")
	parseArgs(fs, args)
	rest := fs.Args()
	if len(rest) < 1 || *addr == "" {
		return fmt.Errorf("usage: remote server add <name> --addr <host:port> [--host N] [--cwd D]")
	}
	name := rest[0]
	// Reject an unusable name here rather than when `server shortcut` later
	// tries to build a file called remote<name>.
	if err := validServerName(name); err != nil {
		return err
	}
	cfg := client.LoadConfig()
	if cfg.Servers == nil {
		cfg.Servers = map[string]client.Server{}
	}
	srv := cfg.Servers[name]
	srv.Addr = *addr
	if *host != "" {
		srv.Hostname = *host
	}
	if *cwd != "" {
		srv.Cwd = *cwd
	}
	cfg.Servers[name] = srv
	if err := client.SaveConfig(cfg); err != nil {
		return err
	}
	fmt.Printf("server %q -> %s\n", name, srv.Addr)
	fmt.Fprintf(os.Stderr, "next: remote --server %s keygen   (its own key), then have the operator enroll the public key\n", name)
	return nil
}

func serverRemove(name string) error {
	cfg := client.LoadConfig()
	if _, ok := cfg.Servers[name]; !ok {
		return fmt.Errorf("unknown server %q", name)
	}
	delete(cfg.Servers, name)
	if err := client.SaveConfig(cfg); err != nil {
		return err
	}
	// The key and session stay on disk deliberately: dropping a profile is a
	// config edit, not an instruction to destroy credentials. Say where they are.
	fmt.Fprintf(os.Stderr, "removed %q from the config; its key and session remain under %s (delete them yourself if that is what you meant)\n",
		name, client.ServerDir(name))
	return nil
}

// serverShortcut writes remote<name> wrappers next to this executable so a
// directory that only ever talks to one machine can say `remotework run ...` and
// never spell out --server. Both a POSIX and a cmd wrapper are produced because
// the same host drives this tool from bash and from PowerShell.
// validServerName checks a name before it is used to build a file name. Without
// this, `server shortcut ../evil` would write outside --dir, and a name with a
// space or a pipe would produce a wrapper nobody can invoke.
func validServerName(name string) error {
	if name == "" {
		return fmt.Errorf("server name is empty")
	}
	if name == "." || name == ".." {
		return fmt.Errorf("server name %q is not usable as a file name", name)
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-' || r == '_' || r == '.':
		default:
			return fmt.Errorf("server name %q contains %q; use letters, digits, '-', '_' or '.'", name, string(r))
		}
	}
	return nil
}

// psEscapeSingle doubles single quotes so a path can sit inside a PowerShell
// literal string, where everything else (including backslashes) is taken
// verbatim.
func psEscapeSingle(s string) string { return strings.ReplaceAll(s, "'", "''") }

// wrapperScripts renders the three shortcut wrappers for one server.
//
// The .ps1 exists because of a real defect: a .cmd cannot be invoked safely from
// PowerShell. PowerShell builds a command line for cmd.exe without escaping it
// for cmd, and cmd re-parses that line *before* the batch file runs — so
// `remotework grep 'A|B'` had cmd execute `B` as a command, and `A>B` created a
// file named B. Nothing written inside the .cmd can prevent that. PowerShell
// prefers a .ps1 over a .cmd of the same name, so adding one routes PowerShell
// around the problem; the .cmd stays because it is still correct for someone
// typing in cmd.exe with quotes.
//
// The exe path is embedded absolutely rather than resolved next to the wrapper:
// --dir routinely points somewhere else on PATH (~/bin), where no copy of the
// binary lives.
func wrapperScripts(exe, name, cwd string) (sh, ps1, cm string) {
	// Forward slashes for the POSIX wrapper, because backslashes are escapes
	// inside a bash double-quoted word.
	shExe := strings.ReplaceAll(exe, "\\", "/")

	shCwd, psCwd, psRestore, cmCwd := "", "", "", ""
	if cwd != "" {
		// bash and cmd each get a scoped environment for free (a subshell,
		// setlocal). A .ps1 runs inside the caller's own PowerShell process, so
		// it has to put REMOTE_CWD back or every later command in that session
		// would inherit this machine's base dir.
		shCwd = "export REMOTE_CWD='" + strings.ReplaceAll(cwd, "'", `'\''`) + "'\n"
		psCwd = "$__rcwd = $env:REMOTE_CWD\n$env:REMOTE_CWD = '" + psEscapeSingle(cwd) + "'\n"
		psRestore = " finally { $env:REMOTE_CWD = $__rcwd }"
		cmCwd = "setlocal\r\nset \"REMOTE_CWD=" + cwd + "\"\r\n"
	}

	sh = "#!/usr/bin/env bash\n" +
		"# generated by: remote server shortcut " + name + "\n" +
		"# Arguments go through untouched; remote maps its local paths itself.\n" +
		"export MSYS_NO_PATHCONV=1\n" +
		shCwd +
		"exec \"" + shExe + "\" --server " + name + " \"$@\"\n"

	invoke := "& '" + psEscapeSingle(exe) + "' --server " + name + " @args"
	if psRestore != "" {
		invoke = "try { " + invoke + " }" + psRestore
	}
	ps1 = "# generated by: remote server shortcut " + name + "\r\n" +
		psCwd + invoke + "\r\nexit $LASTEXITCODE\r\n"

	cm = "@echo off\r\n" +
		"rem generated by: remote server shortcut " + name + "\r\n" +
		"rem NOTE: calling this from PowerShell mangles | & < > ^ — PowerShell\r\n" +
		"rem picks remote" + name + ".ps1 instead, which forwards argv natively.\r\n" +
		cmCwd +
		"\"" + exe + "\" --server " + name + " %*\r\n"
	return sh, ps1, cm
}
func serverShortcut(args []string) error {
	fs := newFlags("server shortcut")
	dir := fs.String("dir", "", "where to write the wrappers (default: the current directory; pass a PATH directory here if you want them installed straight away)")
	cwd := fs.String("cwd", "", "base dir for short remote paths (baked in as REMOTE_CWD; default: the profile's --cwd, resolved at call time)")
	parseArgs(fs, args)
	rest := fs.Args()
	if len(rest) < 1 {
		return fmt.Errorf("usage: remote server shortcut <name> [--dir <dir>] [--cwd <dir>]")
	}
	name := rest[0]
	if err := validServerName(name); err != nil {
		return err
	}
	cfg := client.LoadConfig()
	if _, ok := cfg.Servers[name]; !ok {
		return fmt.Errorf("unknown server %q; add it first with `remote server add`", name)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	outDir, err := localPath(*dir)
	if err != nil {
		return err
	}
	if outDir == "" {
		// The current directory, not the one holding the executable: that one is
		// often already on PATH, and writing into a PATH directory is exactly the
		// install step this command leaves to you.
		if here, aerr := filepath.Abs("."); aerr == nil {
			outDir = here
		} else {
			outDir = filepath.Dir(self)
		}
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	shPath := filepath.Join(outDir, "remote"+name)
	ps1Path := shPath + ".ps1"
	cmdPath := shPath + ".cmd"

	cwdSet := false
	fs.Visit(func(f *flag.Flag) { cwdSet = cwdSet || f.Name == "cwd" })
	existing := func(p string) string { b, _ := os.ReadFile(p); return string(b) }
	baseDir, kept := shortcutCwd(cwdSet, *cwd, existing(ps1Path), existing(cmdPath), existing(shPath))

	sh, ps1, cm := wrapperScripts(self, name, baseDir)
	for _, w := range []struct {
		path string
		body string
		mode os.FileMode
	}{{shPath, sh, 0o755}, {ps1Path, ps1, 0o644}, {cmdPath, cm, 0o644}} {
		if err := os.WriteFile(w.path, []byte(w.body), w.mode); err != nil {
			return err
		}
	}
	fmt.Printf("%s\n%s\n%s\n", shPath, ps1Path, cmdPath)
	fmt.Fprintf(os.Stderr, "generated in %s. Nothing was put on PATH; to do that, copy them yourself\n", outDir)
	fmt.Fprintf(os.Stderr, "(or re-run with --dir <a PATH directory>):\n")
	fmt.Fprintf(os.Stderr, "  Copy-Item '%s','%s','%s','%s' -Destination '<a directory on your PATH>'\n", shPath, ps1Path, cmdPath, self)
	fmt.Fprintf(os.Stderr, "then remote%s ... always targets %q\n", name, name)
	fmt.Fprintf(os.Stderr, "PowerShell picks the .ps1 (argv forwarded as-is); bash picks the extensionless one;\n")
	fmt.Fprintf(os.Stderr, "the .cmd is only for typing in cmd.exe, where you must quote args containing | & < > ^\n")
	switch {
	case kept:
		fmt.Fprintf(os.Stderr, "short paths resolve against %s, kept from the wrappers this replaced (--cwd <dir> changes it, --cwd= drops it)\n", baseDir)
	case baseDir != "":
		fmt.Fprintf(os.Stderr, "short paths resolve against %s (remote%s cat go.mod)\n", baseDir, name)
	case cfg.Servers[name].Cwd != "":
		fmt.Fprintf(os.Stderr, "short paths resolve against the profile's base dir %s\n", cfg.Servers[name].Cwd)
	default:
		fmt.Fprintf(os.Stderr, "warning: no base dir: short paths will be refused, and run without --cwd lands in remoted's own directory; pass --cwd <dir>\n")
	}
	return nil
}

// currentServer resolves the selected profile, so every command agrees on which
// machine "this" is.
func currentServer() (string, client.Server, client.Config, error) {
	cfg := client.LoadConfig()
	name, srv, err := cfg.Resolve(selectedServer)
	return name, srv, cfg, err
}

func mustSession() (client.Session, *client.Client, error) {
	// A session passed in the environment is the caller's own: used as given.
	if blob := os.Getenv("REMOTE_SESSION"); blob != "" {
		s, err := client.DecodeSession(blob)
		if err != nil {
			return client.Session{}, nil, err
		}
		return s, client.New(s.Addr), nil
	}
	name, srv, _, err := currentServer()
	if err != nil {
		return client.Session{}, nil, err
	}
	if s, ok := cachedSession(client.LoadSessionBlob(name), srv.Addr); ok {
		return s, client.New(s.Addr), nil
	}
	s, err := autoLogin()
	if err != nil {
		return client.Session{}, nil, fmt.Errorf("not logged in to %q, and logging in automatically failed: %v", name, err)
	}
	fmt.Fprintf(os.Stderr, "[logged in to %q]\n", name)
	return s, client.New(s.Addr), nil
}

// ---- commands ----

func cmdUse(args []string) error {
	fs := newFlags("use")
	addr := fs.String("addr", "", "server host:port")
	host := fs.String("host", "", "expected server hostname")
	cwd := fs.String("cwd", "", "default working dir for `run` (avoids the daemon's cwd, e.g. System32)")
	identity := fs.String("identity", "", "identity key file (default ~/.remote/id.key)")
	parseArgs(fs, args)

	cfg := client.LoadConfig()
	name := selectedServer
	if name == "" {
		return fmt.Errorf("no server named; pass --server <name> or use the remote<name> shortcut")
	}
	srv := cfg.Servers[name]
	if *addr != "" {
		srv.Addr = *addr
	}
	if *host != "" {
		srv.Hostname = *host
	}
	if *cwd != "" {
		srv.Cwd = *cwd
	}
	if *identity != "" {
		srv.Identity = *identity
	}
	if srv.Addr == "" {
		return fmt.Errorf("server %q has no address yet; pass --addr <host:port>", name)
	}
	if cfg.Servers == nil {
		cfg.Servers = map[string]client.Server{}
	}
	cfg.Servers[name] = srv
	if err := client.SaveConfig(cfg); err != nil {
		return err
	}
	fmt.Printf("saved server %q: addr=%s host=%s cwd=%s\n", name, srv.Addr, srv.Hostname, srv.Cwd)
	return nil
}

// cmdKeygen creates this machine's identity key and prints exactly what the
// operator needs to enroll it: the public key plus every local address/MAC
// candidate. Nothing here is secret except the file it writes (0600).
func cmdKeygen(args []string) error {
	fs := newFlags("keygen")
	out := fs.String("out", "", "where to write the private key (default ~/.remote/id.key)")
	force := fs.Bool("force", false, "replace an existing identity key (logins stop working until the operator enrolls the new public key)")
	parseArgs(fs, args)
	// Each server gets its own key, so the default location is that server own
	// directory rather than one global identity shared across machines.
	path, err := localPath(*out)
	if err != nil {
		return err
	}
	owner := ""
	if path == "" {
		name, _, cfg, rerr := currentServer()
		if rerr != nil {
			return rerr
		}
		path, owner = cfg.IdentityPath(name), name
	}
	pub, err := client.NewIdentity(path, *force)
	if err != nil {
		return err
	}
	if owner != "" {
		fmt.Fprintf(os.Stderr, "identity for server %q written to %s\n", owner, path)
	}
	fmt.Println("=== PUBLIC KEY (send this to the operator) ===")
	fmt.Println(proto.EncodePubKey(pub))
	fmt.Println("=============================================")
	if lines := client.LocalAddresses(); len(lines) > 0 {
		fmt.Fprintln(os.Stderr, "this machine's addresses — hand over the pair the server sees:")
		for _, l := range lines {
			fmt.Fprintln(os.Stderr, "  "+l)
		}
	}
	fmt.Fprintln(os.Stderr, "operator:  remoted client add --name <name> --ip <ip> --mac <mac> --pubkey <the key above>")
	fmt.Fprintln(os.Stderr, "then just use it: the first command logs in by itself (nothing to install — the public key is the whole enrollment)")
	return nil
}

func cmdLogin(args []string) error {
	fs := newFlags("login")
	addr := fs.String("addr", "", "server host:port (default from `remote use`)")
	host := fs.String("host", "", "expected hostname (default from `remote use`)")
	keyFlag := fs.String("key", "", "shared key (else REMOTE_KEY env, else stdin)")
	save := fs.Bool("save", false, "cache the session token to ~/.remote/session (clean calls, 12h token on disk)")
	force := fs.Bool("force", false, "mint a new session even if a valid one is cached")
	parseArgs(fs, args)

	name, srv, cfg, rerr := currentServer()
	if rerr != nil {
		return rerr
	}
	serverAddr := firstNonEmpty(*addr, srv.Addr)
	expectHost := firstNonEmpty(*host, srv.Hostname)
	if serverAddr == "" {
		return fmt.Errorf("server %q has no address; run `remote use --addr <host:port>`", name)
	}

	// Idempotent login: if a cached session for this server is still accepted,
	// reuse it. Re-running `login` then keeps the same session (owner), so locks
	// acquired by an earlier `checkout` stay owned and `checkin` still works.
	if !*force {
		if blob := client.LoadSessionBlob(name); blob != "" {
			if cs, err := client.DecodeSession(blob); err == nil && cs.Addr == serverAddr {
				exp, perr := time.Parse(time.RFC3339, cs.AbsExpiry)
				if (perr != nil || exp.After(time.Now())) && client.New(serverAddr).Whoami(cs) {
					fmt.Fprintln(os.Stderr, "reusing cached session (still valid)")
					fmt.Printf("REMOTE_SESSION=%s\n", blob)
					return nil
				}
			}
		}
	}

	c := client.New(serverAddr)

	// Two ways to log in. An explicit shared key (--key / REMOTE_KEY) always wins.
	// Otherwise, if this profile has an identity key, sign the login with it (no
	// password). Only when neither is present do we fall back to prompting for a
	// shared key on stdin.
	keyStr := firstNonEmpty(*keyFlag, os.Getenv("REMOTE_KEY"))
	keyFile := cfg.IdentityPath(name)
	_, keyErr := os.Stat(keyFile)
	var s client.Session
	var err error
	switch {
	case keyStr == "" && keyErr == nil:
		// Public-key auth: sign with this server's own identity key. The key
		// never leaves this machine and there is nothing else to install — the
		// server was given the public half when the machine was enrolled.
		s, err = c.LoginPubkey(keyFile, expectHost)
	default:
		if keyStr == "" {
			// Read one line from stdin so the key need not sit in argv/env.
			fmt.Fprint(os.Stderr, "shared key: ")
			sc := bufio.NewScanner(os.Stdin)
			if sc.Scan() {
				keyStr = strings.TrimSpace(sc.Text())
			}
		}
		if keyStr == "" {
			return fmt.Errorf("no credential for server %q: run `remote --server %s keygen` and have its operator enroll the printed public key, or supply a shared key", name, name)
		}
		// The key is used as-is (raw bytes) — it may be a generated random string or
		// a human-chosen password, no base64 required.
		s, err = c.Login([]byte(keyStr), expectHost)
	}
	if err != nil {
		return err
	}
	// The session blob goes to stdout (for the caller to capture); human notes to
	// stderr so they do not pollute the captured value.
	blob := s.Encode()
	fmt.Fprintf(os.Stderr, "logged in to %s = %s (%s); session valid until %s (idle-sliding)\n",
		name, serverAddr, s.Hostname, s.AbsExpiry)
	if *save {
		if err := client.SaveSessionBlob(name, blob); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "session cached for %q — subsequent `remote` calls need no REMOTE_SESSION\n", name)
	}
	fmt.Printf("REMOTE_SESSION=%s\n", blob)
	return nil
}

func cmdLogout(args []string) error {
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	if err := c.Logout(s); err != nil {
		return err
	}
	if name, _, _, rerr := currentServer(); rerr == nil {
		client.ClearSessionBlob(name)
	}
	fmt.Fprintln(os.Stderr, "logged out")
	return nil
}

func cmdPing(args []string) error {
	fs := newFlags("ping")
	addr := fs.String("addr", "", "server host:port")
	parseArgs(fs, args)
	serverAddr := *addr
	if serverAddr == "" {
		if blob := os.Getenv("REMOTE_SESSION"); blob != "" {
			if s, err := client.DecodeSession(blob); err == nil {
				serverAddr = s.Addr
			}
		}
	}
	if serverAddr == "" {
		if _, srv, _, rerr := currentServer(); rerr == nil {
			serverAddr = srv.Addr
		}
	}
	if serverAddr == "" {
		return fmt.Errorf("no server address")
	}
	pr, err := client.New(serverAddr).Ping()
	if err != nil {
		return err
	}
	fmt.Printf("host=%s version=%s proto=%s pid=%d started=%s\n",
		pr.Hostname, pr.Version, pr.Proto, pr.Pid, pr.StartedAt)
	if pr.Build != "" {
		// The daemon's own build line: without it a redeployed remoted looks
		// identical to a stale one, since the version number rarely moves.
		fmt.Printf("server build: %s\n", pr.Build)
	}
	fmt.Printf("client build: %s\n", proto.ReadBuildInfo().String())
	return nil
}

func cmdRun(args []string) error {
	// Parse manually so flags may appear anywhere — before or after the command —
	// and everything else is the command. This spares the caller (and an agent)
	// from remembering that Go's flag package stops at the first positional.
	var cwd, fileArg, timeoutArg string
	var async, asJSON, stdin, timeoutGiven bool
	var parts []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() string {
			if i+1 < len(args) {
				i++
				return args[i]
			}
			return ""
		}
		switch {
		case a == "--cwd":
			cwd = next()
		case strings.HasPrefix(a, "--cwd="):
			cwd = a[len("--cwd="):]
		case a == "--file":
			fileArg = next()
		case strings.HasPrefix(a, "--file="):
			fileArg = a[len("--file="):]
		case a == "--timeout":
			timeoutArg, timeoutGiven = next(), true
		case strings.HasPrefix(a, "--timeout="):
			timeoutArg, timeoutGiven = a[len("--timeout="):], true
		case a == "--async":
			async = true
		case a == "--json":
			asJSON = true
		case a == "--stdin":
			stdin = true
		case a == "--": // everything after is the command, verbatim
			parts = append(parts, args[i+1:]...)
			i = len(args)
		default:
			parts = append(parts, a)
		}
	}

	var cmdStr string
	switch {
	case fileArg != "":
		// Read the command from a local file — zero shell escaping, even for
		// nested quotes/pipes/multi-line scripts. Write the file, then run it.
		lp, err := localPath(fileArg)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(lp)
		if err != nil {
			return fmt.Errorf("--file: %w", err)
		}
		cmdStr = string(b)
	case stdin:
		cmdStr = string(readStdin())
	default:
		cmdStr = strings.Join(parts, " ")
	}
	if strings.TrimSpace(cmdStr) == "" {
		return fmt.Errorf("empty command")
	}
	timeoutS := 0
	if timeoutGiven {
		var err error
		if timeoutS, err = parseTimeoutSeconds(timeoutArg); err != nil {
			return err
		}
	}

	// Default the working dir from the base dir so `run` doesn't land in the
	// daemon's cwd (e.g. System32); a short --cwd is relative to that same base,
	// exactly like a short path handed to cat/ls/edit.
	if cwd == "" {
		cwd = remoteBase()
	} else if !isAbsRemote(cwd) {
		abs, err := rpath(cwd)
		if err != nil {
			return err
		}
		cwd = abs
	}

	s, c, err := mustSession()
	if err != nil {
		return err
	}
	req := proto.RunRequest{Cmd: cmdStr, Cwd: cwd, Async: async}
	if asJSON {
		req.Format = "json"
	}
	if timeoutS > 0 {
		req.TimeoutMs = int64(timeoutS) * 1000
	}
	resp, err := c.Run(s, req, runHTTPTimeout(timeoutS))
	if err != nil {
		return runErrorHint(err, async)
	}
	if async {
		fmt.Println(resp.JobId)
		return nil
	}
	os.Stdout.WriteString(resp.Stdout)
	os.Stderr.WriteString(resp.Stderr)
	if resp.Truncated {
		fmt.Fprintln(os.Stderr, "[output truncated — use --async + wait for full output]")
	}
	if resp.TimedOut {
		fmt.Fprintf(os.Stderr, "[timed out after %s — process tree killed; partial output above]\n",
			(time.Duration(resp.DurationMs) * time.Millisecond).Round(time.Second))
	}
	if resp.Killed {
		fmt.Fprintln(os.Stderr, "[killed by jobkill; partial output above]")
	}
	os.Exit(resp.ExitCode)
	return nil
}

// parseTimeoutSeconds reads --timeout as whole seconds ("600") or a Go duration
// ("600s", "10m", "1h30m"), rounding a fraction of a second up. It used to be a
// bare strconv.Atoi whose error was dropped, so "600s" became no timeout at all:
// the run went out without one and the server's 60-second default killed it,
// while the caller believed it had ten minutes.
func parseTimeoutSeconds(s string) (int, error) {
	if n, err := strconv.Atoi(s); err == nil {
		if n <= 0 {
			return 0, fmt.Errorf("--timeout must be positive, got %q", s)
		}
		return n, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("--timeout %q: give seconds (600) or a duration (600s, 10m)", s)
	}
	return int((d + time.Second - 1) / time.Second), nil
}

// runHTTPTimeout is how long the client waits for a run: past an explicit
// --timeout by some headroom, and without one not at all. The server then uses
// its configured default, which the client cannot see, and a deadline of the
// client's own (it used to be 10 minutes) gave up on runs the server was still
// executing. The server always ends a run, so a live server cannot leave the
// call hanging.
func runHTTPTimeout(timeoutS int) time.Duration {
	if timeoutS <= 0 {
		return 0
	}
	return time.Duration(timeoutS+30) * time.Second
}

// runErrorHint says where a sync run went when its connection broke after the
// request was sent: the server does not stop a command whose caller leaves, and
// keeps its result to be fetched. A connection that never opened started nothing.
func runErrorHint(err error, async bool) error {
	var ue *url.Error
	var oe *net.OpError
	if async || !errors.As(err, &ue) || (errors.As(err, &oe) && oe.Op == "dial") {
		return err
	}
	return fmt.Errorf("%w\n[the command may still be running on the server: `remote jobs` lists it, `remote wait <id>` fetches its output]", err)
}

// jobTrailer is what wait and job print after the output of a job that has ended.
func jobTrailer(j proto.JobResponse) []string {
	var out []string
	if j.Truncated {
		out = append(out, "[output truncated: a sync run keeps the first 1 MiB of each stream; use --async for everything]")
	}
	switch {
	case j.Status == proto.JobKilled:
		out = append(out, "[job killed]")
	case j.TimedOut:
		out = append(out, "[timed out — process tree killed]")
	}
	return out
}

// cmdJobs lists what is executing on the server: async jobs, and sync runs whose
// callers may long be gone. It answers "is that command still running?" before
// anyone starts it a second time.
func cmdJobs(args []string) error {
	fs := newFlags("jobs")
	all := fs.Bool("all", false, "also list finished jobs (the latest 100)")
	mine := fs.Bool("mine", false, "only what this session started")
	parseArgs(fs, args)
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	r, err := c.Jobs(s, *all)
	if err != nil {
		return err
	}
	jobs := r.Jobs
	if *mine {
		kept := jobs[:0]
		for _, j := range jobs {
			if j.Mine {
				kept = append(kept, j)
			}
		}
		jobs = kept
	}
	if len(jobs) == 0 {
		if *all {
			fmt.Fprintln(os.Stderr, "no jobs")
		} else {
			fmt.Fprintln(os.Stderr, "nothing running (add --all for finished jobs)")
		}
		return nil
	}
	for _, line := range formatJobs(jobs) {
		fmt.Println(line)
	}
	if r.Omitted > 0 {
		fmt.Fprintf(os.Stderr, "[%d older finished job(s) not shown]\n", r.Omitted)
	}
	fmt.Fprintln(os.Stderr, "[* = started by this session. wait <id> follows the output, job <id> shows it so far, jobkill <id> stops it; unread = a sync run that ended after its caller left, wait <id> fetches the result]")
	return nil
}

// formatJobs renders the job list as a header plus one line per job. Start times
// are shown in this machine's local time; ELAPSED is how long it has run so far,
// or ran in total once finished.
func formatJobs(jobs []proto.JobInfo) []string {
	const row = "%-24s %-5s %-17s %-14s %8s  %-10s %s"
	lines := []string{fmt.Sprintf(row, "ID", "KIND", "STATUS", "STARTED", "ELAPSED", "CLIENT", "CMD")}
	for _, j := range jobs {
		started := j.StartedAt
		if t, err := time.Parse(time.RFC3339, j.StartedAt); err == nil {
			started = t.Local().Format("01-02 15:04:05")
		}
		status := j.Status
		if j.Status != proto.JobRunning {
			status = fmt.Sprintf("%s(%d)", j.Status, j.ExitCode)
		}
		if j.Unread {
			status += ",unread"
		}
		client := j.Client
		if j.Mine {
			client += "*"
		}
		lines = append(lines, fmt.Sprintf(row, j.Id, j.Kind, status, started, formatElapsed(j.ElapsedMs), client, j.Cmd))
	}
	return lines
}

func formatElapsed(ms int64) string {
	d := (time.Duration(ms) * time.Millisecond).Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
}

func cmdWait(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: remote wait <jobId>")
	}
	id := args[0]
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	var outOff, errOff int64
	for {
		j, err := c.Job(s, id, outOff, errOff)
		if err != nil {
			return err
		}
		os.Stdout.WriteString(j.Out)
		os.Stderr.WriteString(j.Err)
		outOff, errOff = j.OutNext, j.ErrNext
		if j.Status != proto.JobRunning {
			for _, line := range jobTrailer(j) {
				fmt.Fprintln(os.Stderr, line)
			}
			os.Exit(j.ExitCode)
		}
		time.Sleep(1 * time.Second)
	}
}

func cmdJob(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: remote job <jobId>")
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	j, err := c.Job(s, args[0], 0, 0)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "status=%s exit=%d out=%dB err=%dB\n", j.Status, j.ExitCode, j.OutSize, j.ErrSize)
	os.Stdout.WriteString(j.Out)
	os.Stderr.WriteString(j.Err)
	if j.Status != proto.JobRunning {
		for _, line := range jobTrailer(j) {
			fmt.Fprintln(os.Stderr, line)
		}
	}
	return nil
}

func cmdJobKill(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: remote jobkill <jobId>")
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	j, err := c.KillJob(s, args[0])
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "status=%s\n", j.Status)
	return nil
}

// lsTarget picks what `remote ls` should list. No argument means the base dir —
// the directory every short path in this profile is already relative to, so a
// bare `remote ls` is the obvious way to ask "what is in there?".
func lsTarget(args []string) (string, error) {
	if len(args) > 0 {
		return rpath(args[0])
	}
	p, err := rpath(".")
	if err != nil {
		// Reword it: the user never typed the "." that the generic message
		// complains about.
		return "", fmt.Errorf("`remote ls` with no path lists the base dir, but this profile has none — " +
			"pass a path, or set one with `remote server add <name> --cwd <dir>`")
	}
	return p, nil
}

// lsHeader is the "which directory is this?" line. It is only worth printing
// when the caller did not spell the directory out — with no path at all, or a
// short one, the listing on its own does not identify what was listed. An
// absolute path that came through unchanged needs no echo.
func lsHeader(args []string, resolved string) string {
	if len(args) > 0 && args[0] == resolved {
		return ""
	}
	return resolved
}

func cmdLs(args []string) error {
	fs := newFlags("ls")
	glob := fs.String("glob", "", "only entries whose name matches, e.g. *.log")
	maxEntries := fs.Int("max", 0, "list at most N entries (0 = all); how many matched is still reported")
	namesOnly := fs.Bool("names-only", false, `print just the names, one per line; directories end with \`)
	parseArgs(fs, args)
	rest := fs.Args()
	p, err := lsTarget(rest)
	if err != nil {
		return err
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	r, err := c.Ls(s, p, client.LsOptions{Glob: *glob, Max: *maxEntries})
	if err != nil {
		return err
	}
	// stderr, so piping the listing somewhere still gets just the entries.
	if h := lsHeader(rest, p); h != "" {
		fmt.Fprintf(os.Stderr, "%s:\n", h)
	}
	for _, e := range r.Entries {
		fmt.Println(formatLsEntry(e, *namesOnly))
	}
	if r.Truncated {
		fmt.Fprintf(os.Stderr, "[showing %d of %d entries; narrow with --glob or raise --max]\n", len(r.Entries), r.Matched)
	}
	return nil
}

// formatLsEntry renders one listing line. The default line is the long-standing
// "kind size mtime name"; an entry whose details could not be read shows "?" and
// the reason instead of vanishing.
func formatLsEntry(e proto.LsEntry, namesOnly bool) string {
	if namesOnly {
		name := e.Name
		if e.IsDir {
			name += `\`
		}
		if e.Error != "" {
			name += "  [" + e.Error + "]"
		}
		return name
	}
	if e.Error != "" {
		return fmt.Sprintf("? %10s  %19s  %s  [%s]", "", "", e.Name, e.Error)
	}
	kind := "f"
	if e.IsDir {
		kind = "d"
	}
	return fmt.Sprintf("%s %10d  %s  %s", kind, e.Size, e.ModTime[:min(19, len(e.ModTime))], e.Name)
}

func cmdCat(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: remote cat <path>")
	}
	p, err := rpath(args[0])
	if err != nil {
		return err
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	r, err := c.Cat(s, p)
	if err != nil {
		return err
	}
	os.Stdout.WriteString(r.Content)
	if r.Truncated {
		fmt.Fprintln(os.Stderr, "\n[truncated]")
	}
	return nil
}

// cmdHead/cmdTail/cmdLines all go through the same line-slice endpoint: read a
// few lines of a remote file without pulling the whole thing (or hand-writing
// Get-Content/-Skip equivalents).
func cmdHead(args []string) error {
	return cmdLineSlice(proto.LinesHead, "remote head <path> [-n N] [--no-total]", args)
}

func cmdTail(args []string) error {
	return cmdLineSlice(proto.LinesTail, "remote tail <path> [-n N] [--no-total]", args)
}

func cmdLines(args []string) error {
	return cmdLineSlice(proto.LinesRange, "remote lines <path> --from <first> [--to <last>] [--no-total]", args)
}

func cmdLineSlice(mode, use string, args []string) error {
	fs := newFlags(mode)
	n := fs.Int("n", 10, "number of lines (head/tail)")
	from := fs.Int("from", 0, "first line, 1-based (lines)")
	to := fs.Int("to", 0, "last line, 1-based inclusive; 0 = to end of file (lines)")
	noTotal := fs.Bool("no-total", false, "read only around the requested lines, for UTF-8 logs over 16MB; the total line count is not reported")
	parseArgs(fs, args)
	rest := fs.Args()
	if len(rest) < 1 {
		return fmt.Errorf("usage: %s", use)
	}
	path, err := rpath(rest[0])
	if err != nil {
		return err
	}
	req := proto.LinesRequest{Path: path, Mode: mode, NoTotal: *noTotal}
	if mode == proto.LinesRange {
		if *from < 1 {
			return fmt.Errorf("usage: %s", use)
		}
		req.From, req.To = *from, *to
	} else {
		req.N = *n
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	r, err := c.Lines(s, req)
	if err != nil {
		return err
	}
	if r.From == 0 {
		if r.Total == proto.LinesUnknown {
			fmt.Fprintln(os.Stderr, "no lines matched")
		} else {
			fmt.Fprintf(os.Stderr, "no lines matched (file has %d line(s))\n", r.Total)
		}
		return nil
	}
	if mode == proto.LinesRange {
		for i, ln := range strings.Split(r.Content, "\n") {
			fmt.Printf("%d: %s\n", r.From+i, ln)
		}
		return nil
	}
	fmt.Println(r.Content)
	return nil
}

// parseByteSize parses "500k" / "5m" / "1g" (or a plain byte count) into bytes.
func parseByteSize(s string) (int64, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0, nil
	}
	mult := int64(1)
	switch s[len(s)-1] {
	case 'k':
		mult, s = 1<<10, s[:len(s)-1]
	case 'm':
		mult, s = 1<<20, s[:len(s)-1]
	case 'g':
		mult, s = 1<<30, s[:len(s)-1]
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("bad size (use e.g. 500k, 5m, 1g)")
	}
	return n * mult, nil
}

// grepHitCap is the server's own ceiling on hits per request (grepMaxHits there).
const grepHitCap = 1000

// grepRequest turns grep's arguments into the request. It refuses what would
// otherwise be silently dropped: a --max-hits outside what the server honours,
// and positional arguments beyond the pattern and the one path.
func grepRequest(args []string) (proto.GrepRequest, error) {
	fs := newFlags("grep")
	recurse := fs.Bool("recurse", false, "recurse into subdirectories")
	ic := fs.Bool("i", false, "case-insensitive")
	glob := fs.String("glob", "", "filename filter, e.g. *.go")
	noGBK := fs.Bool("no-gbk", false, "do not decode ANSI/GBK lines; they cannot take part")
	maxSize := fs.String("max-size", "", "skip files larger than this, e.g. 5m (k/m/g suffix)")
	maxHits := fs.Int("max-hits", 0, "stop after N hits, 1-1000 (default 1000)")
	parseArgs(fs, args)
	rest := fs.Args()
	if len(rest) < 2 {
		return proto.GrepRequest{}, fmt.Errorf("usage: remote grep [flags] <pattern> <path>")
	}
	if len(rest) > 2 {
		return proto.GrepRequest{}, fmt.Errorf("unexpected argument %q: grep takes one pattern and one path "+
			"(quote a pattern that contains spaces; search several paths with --recurse from a common parent)", rest[2])
	}
	hitsSet := false
	fs.Visit(func(f *flag.Flag) { hitsSet = hitsSet || f.Name == "max-hits" })
	if hitsSet && (*maxHits < 1 || *maxHits > grepHitCap) {
		return proto.GrepRequest{}, fmt.Errorf("--max-hits must be between 1 and %d", grepHitCap)
	}
	limit, err := parseByteSize(*maxSize)
	if err != nil {
		return proto.GrepRequest{}, err
	}
	path, err := rpath(rest[1])
	if err != nil {
		return proto.GrepRequest{}, err
	}
	return proto.GrepRequest{
		Pattern: rest[0], Path: path, Recurse: *recurse, IgnoreCase: *ic, Glob: *glob,
		NoGBK: *noGBK, MaxFileSize: limit, MaxHits: *maxHits,
	}, nil
}

func cmdGrep(args []string) error {
	req, err := grepRequest(args)
	if err != nil {
		return err
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	r, err := c.Grep(s, req)
	if err != nil {
		return err
	}
	decoded := 0
	for _, h := range r.Hits {
		if h.TextError != "" {
			fmt.Printf("%s:%d:[%s]\n", h.File, h.Line, h.TextError)
		} else {
			fmt.Printf("%s:%d:%s\n", h.File, h.Line, h.Text)
		}
		if h.Encoding != "" {
			decoded++
		}
	}
	if decoded > 0 {
		fmt.Fprintf(os.Stderr, "[%d hit(s) decoded from GBK/ANSI files]\n", decoded)
	}
	if r.SkippedCount > 0 {
		fmt.Fprintf(os.Stderr, "[skipped %d file(s), e.g.", r.SkippedCount)
		for i, sk := range r.Skipped {
			if i >= 5 {
				break
			}
			fmt.Fprintf(os.Stderr, " %s(%s)", sk.File, sk.Reason)
		}
		fmt.Fprintln(os.Stderr, "]")
	}
	if n := 0; true {
		for _, sk := range r.Skipped {
			if sk.Reason == proto.GrepSkipUnreadable {
				n++
			}
		}
		if n > 0 {
			// Without this, an incomplete search is indistinguishable from a
			// thorough one that found nothing.
			fmt.Fprintf(os.Stderr, "[INCOMPLETE: %d path(s) could not be read — results may be missing hits]\n", n)
		}
	}
	if r.Truncated {
		fmt.Fprintln(os.Stderr, "[hit limit reached]")
	}
	return nil
}

// cmdBytes prints one byte range of a remote file: decoded text by default, a
// hex dump with --hex (for binary data).
func cmdBytes(args []string) error {
	fs := newFlags("bytes")
	from := fs.Int64("from", 0, "0-based byte offset")
	length := fs.Int64("len", 0, "bytes to read (default: to the end, cap 1MB)")
	hexOut := fs.Bool("hex", false, "render a hex dump (binary data)")
	parseArgs(fs, args)
	rest := fs.Args()
	if len(rest) < 1 {
		return fmt.Errorf("usage: remote bytes <path> --from <offset> [--len <n>] [--hex]")
	}
	path, err := rpath(rest[0])
	if err != nil {
		return err
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	r, err := c.Bytes(s, proto.BytesRequest{Path: path, From: *from, Len: *length, Hex: *hexOut})
	if err != nil {
		return err
	}
	fmt.Fprint(os.Stdout, r.Content)
	if !strings.HasSuffix(r.Content, "\n") {
		fmt.Println()
	}
	note := ""
	if r.Truncated {
		note = ", truncated"
	}
	enc := ""
	if r.Encoding != "" {
		enc = " enc=" + r.Encoding
	}
	fmt.Fprintf(os.Stderr, "[bytes %d..%d of %d%s%s]\n", r.From, r.From+r.Len, r.TotalSize, enc, note)
	return nil
}

func cmdEdit(args []string) error {
	fs := newFlags("edit")
	all := fs.Bool("all", false, "replace every occurrence (default: require unique)")
	gbk := fs.Bool("gbk", false, "treat <old>/<new> as ANSI/GBK text (edit a GBK file in place, byte for byte)")
	parseArgs(fs, args)
	rest := fs.Args()
	if len(rest) < 3 {
		return fmt.Errorf("usage: remote edit <path> <old> <new> [--all] [--gbk]")
	}
	path, err := rpath(rest[0])
	if err != nil {
		return err
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	r, err := c.Edit(s, proto.EditRequest{Path: path, Old: rest[1], New: rest[2], All: *all, GBK: *gbk})
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "replaced %d occurrence(s)\n", r.Replaced)
	return nil
}

// lineEditText resolves the text to write in. --file and --stdin exist because a
// multi-line block through argv is a quoting minefield, and multi-line is the
// common case for an insert or a replace.
func lineEditText(fileArg string, useStdin bool, rest []string) (string, error) {
	switch {
	case fileArg != "":
		lp, err := localPath(fileArg)
		if err != nil {
			return "", err
		}
		b, err := os.ReadFile(lp)
		if err != nil {
			return "", fmt.Errorf("--file: %w", err)
		}
		return string(b), nil
	case useStdin:
		return string(readStdin()), nil
	case len(rest) > 1:
		return strings.Join(rest[1:], " "), nil
	}
	return "", fmt.Errorf("no text given: pass it as arguments, or use --file <local> / --stdin")
}

// cmdLineEdit backs insert/delline/replline/append. They share one server op
// because they share the thing that matters: the file is spliced byte-wise, so
// line endings outside the edited range are never rewritten.
func cmdLineEdit(op string, args []string) error {
	fs := newFlags(op)
	from := fs.Int("from", 0, "1-based line number to act on")
	to := fs.Int("to", 0, "1-based last line of the range (default: same as --from)")
	after := fs.Int("after", 0, "insert after this line")
	before := fs.Int("before", 0, "insert before this line")
	fileArg := fs.String("file", "", "take the text from this local file (zero escaping)")
	useStdin := fs.Bool("stdin", false, "take the text from standard input")
	gbk := fs.Bool("gbk", false, "encode the text as ANSI/GBK first, to edit a GBK file in place")
	create := fs.Bool("create", false, "append only: create the file if it does not exist yet")
	parseArgs(fs, args)
	rest := fs.Args()
	if len(rest) < 1 {
		return fmt.Errorf("usage: remote %s <path> ...", op)
	}
	path, err := rpath(rest[0])
	if err != nil {
		return err
	}
	if *create && op != proto.LineOpAppend {
		return fmt.Errorf("--create only applies to `remote append` (the other ops need existing lines to address)")
	}
	req := proto.LineEditRequest{Path: path, Op: op, From: *from, To: *to, GBK: *gbk, Create: *create}

	switch op {
	case proto.LineOpInsert:
		if *before > 0 {
			req.From, req.Before = *before, true
		} else if *after > 0 {
			req.From = *after
		}
		if req.From < 1 {
			return fmt.Errorf("usage: remote insert <path> --after N | --before N  (<text> | --file <local> | --stdin)")
		}
	case proto.LineOpDelete:
		if req.From < 1 {
			return fmt.Errorf("usage: remote delline <path> --from A [--to B]")
		}
	case proto.LineOpReplace:
		if req.From < 1 {
			return fmt.Errorf("usage: remote replline <path> --from A [--to B]  (<text> | --file <local> | --stdin)")
		}
	}
	if op != proto.LineOpDelete {
		t, err := lineEditText(*fileArg, *useStdin, rest)
		if err != nil {
			return err
		}
		req.Text = t
	}

	s, c, err := mustSession()
	if err != nil {
		return err
	}
	r, err := c.LineEdit(s, req)
	if err != nil {
		return err
	}
	msg := fmt.Sprintf("%s %s: +%d -%d line(s), file now %d lines", r.Op, r.Path, r.Added, r.Removed, r.TotalLines)
	if r.EOL != "" {
		msg += " (new lines end with " + r.EOL + ", matching the file)"
	}
	fmt.Fprintln(os.Stderr, msg)
	if r.Note != "" {
		fmt.Fprintln(os.Stderr, "  "+r.Note)
	}
	return nil
}

func cmdPush(args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: remote push <local> <remote>")
	}
	dst, err := rpath(args[1])
	if err != nil {
		return err
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	local, err := localPath(args[0])
	if err != nil {
		return err
	}
	if err := c.Upload(s, local, dst); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "pushed %s -> %s\n", local, dst)
	return nil
}

func cmdPull(args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: remote pull <remote> <local>")
	}
	src, err := rpath(args[0])
	if err != nil {
		return err
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	local, err := localPath(args[1])
	if err != nil {
		return err
	}
	n, err := c.Download(s, src, local)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "pulled %s -> %s (%d bytes)\n", src, local, n)
	return nil
}

func cmdShot(args []string) error {
	fs := newFlags("shot")
	primary := fs.Bool("primary", false, "primary monitor only (default: all)")
	parseArgs(fs, args)
	out := "shot.png"
	if r := fs.Args(); len(r) > 0 {
		out = r[0]
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	if out, err = localPath(out); err != nil {
		return err
	}
	n, err := c.Shot(s, *primary, out)
	if err != nil {
		return err
	}
	fmt.Printf("saved screenshot -> %s (%d bytes)\n", out, n)
	return nil
}

func cmdGrab(args []string) error {
	out := "clip.png"
	if len(args) > 0 {
		out = args[0]
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	info, err := c.ClipInfo(s)
	if err != nil {
		return err
	}
	switch info["kind"] {
	case "text":
		fmt.Println(info["text"])
	case "files":
		if files, ok := info["files"].([]any); ok {
			for _, f := range files {
				fmt.Println(f)
			}
		}
	case "image":
		if out, err = localPath(out); err != nil {
			return err
		}
		n, err := c.ClipImage(s, out)
		if err != nil {
			return err
		}
		fmt.Printf("saved clipboard image -> %s (%d bytes)\n", out, n)
	default:
		fmt.Fprintln(os.Stderr, "clipboard is empty")
	}
	return nil
}

// ---- lock commands ----

func parseTTLms(s string) int64 {
	if s == "" {
		return 0
	}
	if d, err := time.ParseDuration(s); err == nil {
		return d.Milliseconds()
	}
	if n, err := strconv.Atoi(s); err == nil {
		return int64(n) * 1000 // bare number => seconds
	}
	return 0
}

// extractTTL pulls --ttl <dur> out of args, returning the ms and the remainder.
func extractTTL(args []string) (int64, []string) {
	var ttl int64
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--ttl":
			if i+1 < len(args) {
				i++
				ttl = parseTTLms(args[i])
			}
		case strings.HasPrefix(a, "--ttl="):
			ttl = parseTTLms(a[len("--ttl="):])
		default:
			rest = append(rest, a)
		}
	}
	return ttl, rest
}

func cmdLock(args []string) error {
	ttl, rest := extractTTL(args)
	hard, rest2 := popFlag(rest, "--hard")
	reason, paths := popValueFlag(rest2, "--reason")
	if len(paths) == 0 {
		return fmt.Errorf("usage: remote lock <path...> [--ttl 10m] [--hard] [--reason <what you are doing>]")
	}
	paths, err := rpaths(paths)
	if err != nil {
		return err
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	r, err := c.Lock(s, paths, ttl, hard, reason)
	if err != nil {
		return err // includes "path held by X until T" on conflict
	}
	for _, g := range r.Grants {
		fmt.Printf("locked %s  token=%s  until %s  (baseline crc=%d size=%d)\n",
			g.Path, g.Token, g.ExpiresAt, g.Crc32, g.Size)
	}
	return nil
}

func cmdUnlock(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: remote unlock <path...>")
	}
	args, err := rpaths(args)
	if err != nil {
		return err
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	// Supply stored fencing tokens when we have them; the server also accepts an
	// owner-only unlock, so bare paths work too.
	var tokens []string
	for _, p := range args {
		if g, ok := client.GetGrant(p); ok {
			tokens = append(tokens, g.Token)
		} else {
			tokens = append(tokens, "")
		}
	}
	if err := c.Unlock(s, args, tokens); err != nil {
		return err
	}
	for _, p := range args {
		client.RemoveGrant(p)
	}
	fmt.Fprintln(os.Stderr, "unlocked")
	return nil
}

func cmdRenew(args []string) error {
	ttl, paths := extractTTL(args)
	if len(paths) == 0 {
		return fmt.Errorf("usage: remote renew <path...> [--ttl 10m]")
	}
	paths, err := rpaths(paths)
	if err != nil {
		return err
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	var tokens []string
	for _, p := range paths {
		if g, ok := client.GetGrant(p); ok {
			tokens = append(tokens, g.Token)
		} else {
			tokens = append(tokens, "")
		}
	}
	if err := c.Renew(s, paths, tokens, ttl); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "renewed")
	return nil
}

func cmdLocks(args []string) error {
	fs := newFlags("locks")
	mine := fs.Bool("mine", false, "only the locks this session holds")
	asJSON := fs.Bool("json", false, "emit the raw lock list as JSON")
	path := fs.String("path", "", "only the lock on this path (short paths allowed)")
	parseArgs(fs, args)

	want := ""
	if *path != "" {
		p, err := rpath(*path)
		if err != nil {
			return err
		}
		want = strings.ToLower(filepath.Clean(p))
	}

	s, c, err := mustSession()
	if err != nil {
		return err
	}
	r, err := c.Locks(s)
	if err != nil {
		return err
	}
	locks := filterLocks(r.Locks, *mine, want)

	if *asJSON {
		// Raw list, so another tool (or another agent) can consume it without
		// parsing the human line.
		b, err := json.MarshalIndent(proto.LocksResponse{Locks: locks}, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(b))
		return nil
	}
	if len(locks) == 0 {
		fmt.Fprintln(os.Stderr, "no locks held")
		return nil
	}
	for _, l := range locks {
		fmt.Println(lockLine(l))
	}
	return nil
}

// filterLocks narrows the server's list client-side; the server always returns
// everything so "who else holds what" stays answerable.
func filterLocks(in []proto.LockInfo, mine bool, normPath string) []proto.LockInfo {
	out := make([]proto.LockInfo, 0, len(in))
	for _, l := range in {
		if mine && !l.Mine {
			continue
		}
		if normPath != "" && strings.ToLower(filepath.Clean(l.Path)) != normPath {
			continue
		}
		out = append(out, l)
	}
	return out
}

// lockLine renders one lock. It leads with the machine, because that is what a
// human or another agent recognises; the session id stays alongside it since
// two agents on one machine are separate lock owners and only the session tells
// them apart. The reason matters most when the lock is someone else's: it is
// the difference between "blocked, no idea why" and "blocked, they are
// rewriting AGENTS.md, go do something else".
func lockLine(l proto.LockInfo) string {
	kind := "soft"
	if l.Hard {
		kind = "hard"
	}
	who := "session=" + l.Owner
	if l.Client != "" {
		who = "client=" + l.Client
		if l.SrcIP != "" {
			who += " (" + l.SrcIP + ")"
		}
		who += "  session=" + l.Owner
	}
	line := fmt.Sprintf("%s  %s  %s  until %s", l.Path, who, kind, l.ExpiresAt)
	if l.AcquiredAt != "" {
		line += "  since " + l.AcquiredAt
	}
	if l.Mine {
		line += "  <- mine"
	}
	if l.Reason != "" {
		line += "\n    reason: " + l.Reason
	}
	return line
}

func cmdCheckout(args []string) error {
	ttl, rest := extractTTL(args)
	hard, rest := popFlag(rest, "--hard")
	reason, rest := popValueFlag(rest, "--reason")
	if len(rest) < 2 {
		return fmt.Errorf("usage: remote checkout <remote> <local> [--ttl 10m] [--hard] [--reason <what you are doing>]")
	}
	remote, local := rest[0], rest[1]
	local, err := localPath(local)
	if err != nil {
		return err
	}
	remote, err = rpath(remote)
	if err != nil {
		return err
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	r, err := c.Lock(s, []string{remote}, ttl, hard, reason)
	if err != nil {
		return err
	}
	g := r.Grants[0]
	// Pull the current content (unless the file does not exist yet).
	if g.Size >= 0 {
		if _, err := c.Download(s, remote, local); err != nil {
			_ = c.Unlock(s, []string{remote}, []string{g.Token})
			return fmt.Errorf("locked but pull failed (lock released): %w", err)
		}
	} else {
		_ = os.WriteFile(local, nil, 0o644) // new file: start empty locally
	}
	if err := client.SaveGrant(client.GrantRec{
		Remote: remote, Local: local, Token: g.Token,
		BaseCrc: g.Crc32, BaseSize: g.Size, ExpiresAt: g.ExpiresAt,
	}); err != nil {
		return err
	}
	fmt.Printf("checked out %s -> %s (locked until %s). Edit, then: remote checkin %s %s\n",
		remote, local, g.ExpiresAt, local, remote)
	return nil
}

func cmdCheckin(args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: remote checkin <local> <remote>")
	}
	local, err := localPath(args[0])
	if err != nil {
		return err
	}
	remote, err := rpath(args[1])
	if err != nil {
		return err
	}
	g, ok := client.GetGrant(remote)
	if !ok {
		return fmt.Errorf("no lock grant for %s — use `remote checkout` first (or lock + a manual commit)", remote)
	}
	s, c, err := mustSession()
	if err != nil {
		return err
	}
	res, err := c.Commit(s, local, remote, g.Token, g.BaseCrc, g.BaseSize, true)
	if err != nil {
		return err // baseline_diff / not_owner / integrity surfaced here
	}
	client.RemoveGrant(remote)
	fmt.Printf("checked in %s -> %s (new crc=%d size=%d, unlocked)\n", local, remote, res.Crc32, res.Size)
	return nil
}

// ---- remote path resolution ----

// remoteBase is the directory short remote paths are resolved against:
// REMOTE_CWD (baked into the `remote<name>` wrapper by `server shortcut --cwd`)
// wins over the profile's own --cwd.
func remoteBase() string {
	if b := os.Getenv("REMOTE_CWD"); b != "" {
		return b
	}
	if _, srv, _, err := currentServer(); err == nil {
		return srv.Cwd
	}
	return ""
}

// isAbsRemote reports whether p is already absolute on the *daemon's* machine.
// The daemon is Windows-only, so this must not depend on the client's own OS.
func isAbsRemote(p string) bool {
	if strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//") {
		return true // UNC share
	}
	if len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		c := p[0] | 0x20
		return c >= 'a' && c <= 'z' // drive letter
	}
	return false
}

// rpath expands a short path against the base dir. A relative path sent as-is
// would be resolved by the daemon against its OWN process cwd — whatever
// directory it happened to be started from, which differs between a logon-task
// start and a `deploy.ps1` restart. That silently points the same command at
// different files on different days, so refuse instead of guessing.
func rpath(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("empty path")
	}
	if isAbsRemote(p) {
		return p, nil
	}
	base := remoteBase()
	if base == "" {
		return "", fmt.Errorf("short path %q needs a base dir, and none is set: "+
			"`remote server add <name> --cwd <dir>`, or bake one into the wrapper with "+
			"`remote server shortcut <name> --cwd <dir>`; otherwise pass an absolute path", p)
	}
	q := strings.TrimLeft(p, `\/`)
	for strings.HasPrefix(q, `.\`) || strings.HasPrefix(q, "./") {
		q = q[2:]
	}
	q = strings.ReplaceAll(q, "/", `\`)
	base = strings.TrimRight(base, `\/`)
	if q == "" || q == "." {
		return base, nil
	}
	return base + `\` + q, nil
}

// rpaths expands a whole argument list, so `lock a b c` behaves like `lock` of
// each one.
func rpaths(ps []string) ([]string, error) {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		q, err := rpath(p)
		if err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, nil
}

// ---- tiny helpers ----

// popFlag removes a boolean flag from args, reporting whether it was present.

// popValueFlag pulls `--name <value>` (or `--name=<value>`) out of args. lock,
// renew and checkout parse positionally so a path may look like anything, which
// rules out the flag package here.
func popValueFlag(args []string, flag string) (string, []string) {
	val := ""
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == flag && i+1 < len(args):
			val = args[i+1]
			i++
		case strings.HasPrefix(args[i], flag+"="):
			val = strings.TrimPrefix(args[i], flag+"=")
		default:
			rest = append(rest, args[i])
		}
	}
	return val, rest
}
func popFlag(args []string, flag string) (bool, []string) {
	present := false
	rest := make([]string, 0, len(args))
	for _, a := range args {
		if a == flag {
			present = true
			continue
		}
		rest = append(rest, a)
	}
	return present, rest
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
