// Command remoted is the server daemon: it runs on the machine being controlled,
// listens on a LAN port, and executes signed requests from an allowlisted client.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"strings"

	"remote/internal/server"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "serve":
		cmdServe(os.Args[2:])
	case "start":
		mustOK(server.Start())
	case "stop":
		mustOK(server.Stop())
	case "restart":
		_ = server.Stop()
		mustOK(server.Start())
	case "status":
		mustOK(server.Status())
		mustOK(server.PrintPauseStatus(""))
	case "config":
		mustOK(server.ShowConfig())
	case "reload":
		mustOK(server.Reload())
	case "init":
		cmdInit(os.Args[2:])
	case "client":
		cmdClient(os.Args[2:])
	case "auth":
		cmdAuth(os.Args[2:])
	case "pause":
		cmdPause(os.Args[2:])
	case "resume":
		cmdResume(os.Args[2:])
	case "deny":
		cmdDeny(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Println("remoted", server.BuildLine())
	default:
		usage()
		os.Exit(2)
	}
}

func mustOK(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `remoted — remote-control daemon

⚠ 高风险工具 / HIGH-RISK: 为团队共享 AI agent 的便捷协作而设计,安全性考虑极少。
  明文传输;密钥即全部权限;无操作审批/速率限制;来源 IP 有校验但局域网内可仿冒。
  本质是远程命令执行入口,密钥泄露 = 被控机沦陷。仅限可信局域网、你完全掌控的机器;
  勿暴露公网或不可信网络。使用者自负后果。

Usage:
  remoted init --client-ip <IP> --client-pubkey <key> [--client-mac <MAC>]
               [--client-name <name>] [--listen <host:port>]
                                                          # writes config.json and enrolls the first
                                                          # client. --client-pubkey enrolls with no
                                                          # secret created; omit it only for the
                                                          # shared-key path (also supported).
                                                          # This does NOT change the machine: scheduled
                                                          # tasks, firewall rules and ACLs are done by
                                                          # scripts/windows/install.ps1 on purpose.
  remoted start | stop | restart | status      # background daemon (no console window)
  remoted config | reload | version            # show config / apply edits / version
  remoted serve                                # run in foreground (used internally by start)
  remoted client add     --name <n> --pubkey <key> [--ip <IP|CIDR|any>] [--mac <MAC>]
                                                          # enroll a machine by its own public key —
                                                          # nothing secret is created (authorized_keys style).
                                                          # Omit --pubkey for the shared-key credential.
  remoted client rotate  --name <n> --pubkey <new key>    # replace one machine credential (others unaffected)
  remoted client disable --name <n>                       # pause a machine (key kept; cuts off immediately)
  remoted client enable  --name <n>                       # resume a paused machine
  remoted client rm      --name <n>                       # revoke one machine
  remoted client ls                                       # list machines: name/source/state/credential
  remoted pause [<name>] | resume [<name>]                # stop accepting NEW work (running jobs untouched);
                                                          #   with <name> only that client; "status" shows it
  remoted cert issue --name <n> --ip <IP|CIDR> --mac <MAC> --pubkey <key> [--days 90]
                                                          # certificate auth: sign the client's own
                                                          # public key (printed by "remote keygen" on
                                                          # that machine) into a certificate and enroll
                                                          # it (asks first when a human is at the terminal)
  remoted cert policy                                      # show both auth-policy switches
  remoted cert require [on|off]                            # on => ONLY certificate auth is accepted
                                                          #   (legacy shared-key logins get 401/cert_required)
  remoted cert mac     [on|off]                            # on => certificates must be bound to a MAC
                                                          #   (a cert without one gets 401/mac_required)
  remoted deny add <ip|cidr> | rm <ip|cidr> | ls          # denylist (deny wins over every allow rule, incl. 0.0.0.0)
  remoted version

Each machine is its own client. Two credential shapes coexist: a shared key
(legacy, "client add") and a certificate over a client-generated key pair
(preferred). Neither is a single shared secret for everyone.

作者: 皇家救星 (kingstarer)`)
}

func loadOrDie() server.Config {
	dd := server.DataDir()
	cfg, err := server.LoadConfig(server.ConfigPath(dd))
	if err != nil {
		fmt.Fprintf(os.Stderr, "no config at %s (run `remoted install` first): %v\n", server.ConfigPath(dd), err)
		os.Exit(1)
	}
	return cfg
}

func cmdServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	_ = fs.Parse(args)
	if err := server.Serve(loadOrDie()); err != nil {
		fmt.Fprintln(os.Stderr, "serve:", err)
		os.Exit(1)
	}
}

func cmdInit(args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	ip := fs.String("client-ip", "", "LAN IP allowed to connect")
	name := fs.String("client-name", "client-a", "label for the allowed client")
	pubkey := fs.String("client-pubkey", "", "that client public key from `remote keygen` — enrolls it with no secret created")
	mac := fs.String("client-mac", "", "bind that client to a MAC address")
	listen := fs.String("listen", "", "listen address (default 0.0.0.0:9135)")
	force := fs.Bool("force", false, "regenerate the client key even if config exists")
	_ = fs.Parse(args)
	if err := server.Init(server.InitOpts{
		ClientIP: *ip, ClientName: *name, ClientPubkey: *pubkey, ClientMAC: *mac,
		Listen: *listen, Force: *force,
	}); err != nil {
		fmt.Fprintln(os.Stderr, "init:", err)
		os.Exit(1)
	}
}

func cmdClient(args []string) {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: remoted client <add|rotate|rm|ls> ...")
		os.Exit(2)
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("client", flag.ExitOnError)
	name := fs.String("name", "", "client name")
	ip := fs.String("ip", "", "source IP, CIDR, or 'any'")
	key := fs.String("key", "", "legacy shared key/password (default: random). Prefer --pubkey.")
	pubkey := fs.String("pubkey", "", "the public key printed by `remote keygen` on that machine")
	mac := fs.String("mac", "", "bind this client to a MAC address (checked against the ARP table)")
	_ = fs.Parse(rest)

	var err error
	switch sub {
	case "add":
		err = server.AddClient(*name, *ip, *key, *pubkey, *mac, false)
	case "rotate":
		err = server.AddClient(*name, *ip, *key, *pubkey, *mac, true)
	case "rm", "remove":
		err = server.RemoveClient(*name)
	case "disable", "pause":
		err = server.SetClientEnabled(*name, false)
	case "enable", "resume":
		err = server.SetClientEnabled(*name, true)
	case "ls", "list":
		err = server.ListClients()
	default:
		fmt.Fprintln(os.Stderr, "unknown client subcommand:", sub)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "client:", err)
		os.Exit(1)
	}
}

// cmdAuth reports or flips the auth policy. There is nothing to issue here any
// more: a machine is enrolled by its own public key (`client add --pubkey`),
// the way authorized_keys works, so no credential is ever minted for it.
func cmdAuth(args []string) {
	if len(args) < 1 {
		mustOK(server.PrintPolicy(""))
		return
	}
	switch args[0] {
	case "require":
		cmdAuthSwitch("requirePubkey", args[1:])
	case "mac":
		cmdAuthSwitch("requireMac", args[1:])
	case "policy":
		mustOK(server.PrintPolicy(""))
	default:
		fmt.Fprintln(os.Stderr, "unknown auth subcommand:", args[0])
		fmt.Fprintln(os.Stderr, "usage: remoted auth require|mac|policy [on|off]")
		os.Exit(2)
	}
}

// cmdCertSwitch flips one auth-policy switch: `remoted cert require on|off` or
// `remoted cert mac on|off`. With no argument it reports both instead, which is
// what an operator wants when checking how a server admits clients before
// changing anything. The write lands in config.json, which the running daemon
// hot-reloads, so no restart is needed.
func cmdAuthSwitch(field string, args []string) {
	if len(args) == 0 {
		mustOK(server.PrintPolicy(""))
		return
	}
	var on bool
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "on", "yes", "true", "1":
		on = true
	case "off", "no", "false", "0":
		on = false
	default:
		fmt.Fprintf(os.Stderr, "usage: remoted auth %s [on|off]\n", strings.TrimPrefix(strings.ToLower(field), "require"))
		os.Exit(2)
	}
	if field == "requirePubkey" {
		mustOK(server.SetRequirePubkey(on, ""))
		return
	}
	mustOK(server.SetRequireMAC(on, ""))
}

// cmdPause stops accepting NEW work without touching the process — that is
// what `stop` is for. With a name it applies to one client only.
func cmdPause(args []string) {
	name := ""
	if len(args) > 0 {
		name = args[0]
	}
	var err error
	if name == "" {
		err = server.SetPaused(true, "")
	} else {
		err = server.SetClientPaused(name, true, "")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "pause:", err)
		os.Exit(1)
	}
}

func cmdResume(args []string) {
	name := ""
	if len(args) > 0 {
		name = args[0]
	}
	var err error
	if name == "" {
		err = server.SetPaused(false, "")
	} else {
		err = server.SetClientPaused(name, false, "")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "resume:", err)
		os.Exit(1)
	}
}

func macOrNone(mac string) string {
	if mac == "" {
		return "(none — no MAC binding!)"
	}
	return mac
}

// isTerminal reports whether stdin is a terminal, i.e. whether asking a
// question can possibly be answered.
func isTerminal() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

func askYesNo(prompt string, def bool) bool {
	suffix := " [Y/n] "
	if !def {
		suffix = " [y/N] "
	}
	fmt.Fprint(os.Stderr, prompt+suffix)
	sc := bufio.NewScanner(os.Stdin)
	if !sc.Scan() {
		return def
	}
	switch strings.ToLower(strings.TrimSpace(sc.Text())) {
	case "y", "yes", "是":
		return true
	case "n", "no", "否":
		return false
	}
	return def
}

func cmdDeny(args []string) {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: remoted deny <add|rm|ls> [ip|cidr]")
		os.Exit(2)
	}
	var err error
	switch args[0] {
	case "add":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: remoted deny add <ip|cidr>")
			os.Exit(2)
		}
		err = server.AddDenyIP(args[1])
	case "rm", "remove":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: remoted deny rm <ip|cidr>")
			os.Exit(2)
		}
		err = server.RemoveDenyIP(args[1])
	case "ls", "list":
		err = server.ListDenyIPs()
	default:
		fmt.Fprintln(os.Stderr, "unknown deny subcommand:", args[0])
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "deny:", err)
		os.Exit(1)
	}
}
