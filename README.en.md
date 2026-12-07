# remote — LAN Remote Control Tool

English · [简体中文](README.md)

> Let a CLI or AI agent on your machine operate another Windows machine on the same LAN as if it were local: run commands, read and write files, start long-running jobs, and take screenshots.

## What it is, and when to use it

`remote` consists of two single-file Go binaries:

| Role | Binary | Runs on |
|---|---|---|
| Controlled machine | `remoted` | The Windows machine you want to get work done on |
| Controlling machine | `remote` | The machine you (or your AI agent) actually sit at; add it to PATH |

Direct HTTP over the same subnet — **no SSH, no reverse tunnel, no relay service**. Pure Go standard library, zero third-party dependencies, no cgo.

**Typical scenarios:**

1. **AI agent collaboration across machines** — several people or agents drive one controlled machine from their own controlling machines. Each controlling machine has an independent credential that can be revoked individually.
2. **Cross-machine ops** — inspect logs, check processes, and edit configs from your own desk instead of switching to remote desktop repeatedly.
3. **Long-running jobs** — `run --async` keeps the job on the server. A dropped connection or expired token does not kill it; come back with `wait <id>` to fetch incremental output.
4. **Environments without SSH** — the controlled machine is Windows with no SSH service; for cross-subnet setups, the bundled script sets up an SSH reverse tunnel.

## ⚠️ Risks (read this first)

This is **an authenticated remote command execution endpoint**. Convenience was prioritized over security in several places: plaintext HTTP (authentication material cannot be sniffed and replayed, but commands and their output can be seen); **the credential is the entire permission set** — there is no fine-grained authorization, operation approval, or rate limiting. A leaked credential is effectively a compromised controlled machine.

**Use only on a trusted LAN, on machines you fully control. Never expose it to the public internet or an untrusted network. Use at your own risk.**

## Security model

The assumed threat model is "an attacker on the same LAN", and does not exclude the possibility that the controlling machine itself is shared by several people. Three layers of defense:

1. **Firewall inbound rules**: `scripts/windows/sync-firewall.ps1` reads `config.json` and generates rules that restrict inbound access on the port to **registered client source IPs + a single program**. Other machines cannot connect. This layer is **not maintained automatically** — rerun the script after changing the client list.
2. **Application-level IP allowlist**: the server config holds `clients:[{ip,key}]`; a source IP not in the list is rejected outright (a second line of defense if firewall rules are altered).
3. **Per-request signature + replay protection** (two credential modes coexist):
   - **Certificate mode (recommended)**: the client generates an Ed25519 private key locally with `remote keygen` (**never leaves the machine**), hands the **public key** to the controlled machine, and `remoted cert issue` signs it into a certificate bound to **source IP + MAC + validity period**. The server stores only the public key, so **a leaked config cannot impersonate any client**. Login sends the certificate in the body and signs with the client's own private key; the server verifies the certificate signature → source IP → **MAC via the local ARP table** (strict mode rejects if absent; SendARP is never used) → the request signature with the certificate's public key. Every subsequent request is still signed by the private key.
   - **Shared-key mode**: `client add` issues one key per machine; `POST /login` signs once with it to obtain a **session token**. The token is `HMAC(key, tokenId, salt)`, derived independently on both sides and **never transmitted**.
   - In both modes every request signs `METHOD\nPATH\nTS\nNONCE\nSHA256(body)`. The server enforces a ±120s time window, nonce deduplication, and token-to-source-IP binding.
   - Plaintext HTTP is safe from replay, tampering, and credential reuse. Sniffing reveals commands and output but yields nothing that can impersonate a client, so TLS is unnecessary.

**Credentials never land on the controlling machine's disk**: in certificate mode the machine holds only its own private key (`~/.remote/id.key`, mode 0600) and the public certificate; in shared-key mode the user supplies the key in the session (env `REMOTE_KEY`). Session tokens can optionally be cached at `~/.remote/session` (`login --save`); in certificate mode that token contains no key material — just a 12h, IP-bound, revocable handle.

### Multi-machine / credential management (one set per machine, rotated independently)

There is **no single shared key** — every controlling machine is an independent client with its own name, source rule, and credential. Adding a machine, rotating one credential, or revoking one affects only that machine.

**Certificate mode (recommended)** — issue once, passwordless afterwards; the public keys and certificates passed around are public information:

```powershell
# 1. On the client machine: generate a local identity key (private key never leaves), print pubkey + IP/MAC
remote keygen
# 2. On the controlled machine: sign that pubkey into a certificate and register it
remoted cert issue --name ai1 --ip 192.0.2.135 --mac 00-00-5E-00-53-2A --pubkey <pubkey from step 1> --days 90
# 3. On the client machine: save the certificate, then
remote use --addr 192.0.2.95:9135 --host WINHOST01 --cert C:\Users\you\.remote\ai1.cert
remote login --save
```

- **Strict MAC binding**: the server reads **its own** ARP/neighbor table to verify the source MAC; if absent (different subnet, aged entry) → rejected. Reissue after changing NIC or IP.
- **Renewal**: rerun step 2 on the same machine with `--force` (private key unchanged) and replace the certificate file. **Revocation**: `client rm` / `disable --name <n>`. **Lost private key**: run `keygen` again and reissue (old certificate becomes invalid).
- **Certificate expiry** is reported separately as `cert_expired` (the client can self-heal by requesting reissue); all other failures are intentionally opaque to deter probing.

**Shared-key mode** — one key per machine, issued with `client add`. Suitable when running `keygen` on the client is inconvenient (ephemeral containers, one-off machines) or when you want the whole config to be portable:

```powershell
remoted client add    --name lab-pc --ip 192.0.2.200   # add a machine (new key, printed once)
remoted client add    --name ci     --ip 192.0.2.0/24  # source may be a CIDR; --ip any means key-only
remoted client rotate  --name lab-pc                    # rotate only this machine's key
remoted client disable --name lab-pc                    # suspend it (keeps the key; disconnects + removes firewall rule)
remoted client enable  --name lab-pc                    # re-enable it
remoted client rm      --name lab-pc                    # revoke it
remoted client ls                                       # list machines: name/source/status/key fingerprint (never the key)
```

- **Source rules** per client: exact IP, CIDR, or `any`. At login the server tries every client matching the source and accepts the first signature that verifies. Firewall rules must be rebuilt once with `sync-firewall.ps1` to cover the union of all client sources (idempotent, safe to rerun).
- **Rotation is revocation**: rotating a key invalidates the old key immediately, along with any live session derived from it. To contain a leak, rotate that one machine only.
- **Changes are hot-applied**: `client add/rotate/rm` only modifies `config.json`; the running `remoted` reloads on file mtime — no restart, no dropped sessions, no killed jobs.

**Known boundary (stated honestly)**: if several people share the same Windows account on the controlling machine, they are cryptographically indistinguishable — the private key sits in that account's files, and no pure-software scheme can stop someone who can read those files or process memory. Mitigations: 12h sliding token expiry, `remote logout` revocation, credential rotation from the controlled machine at any time, and full server-side audit logs. Real isolation requires separate Windows accounts on the controlling machine (each running `keygen` and registered as its own client), or not sharing the machine.

### Token lifecycle (long jobs are unaffected)

- **Sliding expiry**: 12h by default, reset on every successful request. A long job that keeps polling never expires.
- **Absolute cap**: 7 days by default.
- **Jobs are decoupled from tokens**: a job started with `run --async` lives on the server; token expiry does not kill it. After re-login, `remote wait <id>` picks it up.
- On real expiry the client exits with code 42 and prompts re-login (`token_expired` is emitted once, then the session is cleared).

## Installation (on the controlled machine)

Put `remoted.exe` and `scripts\windows\` on the controlled machine (preserving their relative layout), **read `install.ps1` first**, then run as administrator:

```powershell
pwsh -File scripts\windows\install.ps1 -ClientIP 192.0.2.135 -ClientName clienta
& $env:ProgramData\remote\remoted.exe start     # start in background (no console window); foreground command exits
pwsh -File scripts\windows\sync-firewall.ps1    # recommended: restrict inbound to registered client IPs
```

- Config lives at `C:\ProgramData\remote\config.json` (directory ACL tightened to the current user + SYSTEM).
- Scheduled tasks: `remote` (logon-triggered, interactive user session, highest privileges, runs `remoted start`) and `remote-watchdog` (SYSTEM, every 5 minutes, runs `watchdog.ps1` for health checks and self-healing).

### Why setup lives in scripts, not in the exe

"Copy myself into `%ProgramData%`" + "register a logon-persistent scheduled task" + "change firewall rules", all bundled into an **unsigned, low-prevalence** binary, is exactly the profile that triggers antivirus static ML models as trojan-like. This tool has indeed been flagged by Windows Defender as `Trojan:Win32/Bearfoos.A!ml`, along with both scheduled tasks. Moving those actions into PowerShell scripts removes the commands and strings from the exe; more importantly, every step requiring admin rights can be read line by line before execution — nobody reads a 10 MB Go binary the same way.

The program therefore only does ordinary things: create directories, read and write its own config, listen, run commands, and write logs. `remoted init` **only writes `config.json`**; there is no `install` / `uninstall` / `watchdog` subcommand. Likewise `remote server shortcut` only generates a wrapper script and prints the copy command — it never installs anything into PATH by itself.

Scripts are Windows-only for now (as is the server). When Linux support arrives: scheduled task → systemd **user** unit, `netsh` → nftables/ufw, `icacls` → chmod.

### Process management (nginx style, no console window)

`remoted start` spawns a `serve` child with `CREATE_NO_WINDOW` and exits immediately; the background daemon occupies no console window (`MainWindowHandle=0`) and runs in the interactive session (required for screenshots and clipboard access).

| Command | Effect |
|---|---|
| `remoted start` | Start in background (reports if already running) |
| `remoted stop` | Stop the daemon by pidfile |
| `remoted restart` | Stop then start |
| `remoted status` | Whether it is running + pid/listen/version/start time |
| `remoted config` | Print current config (client keys shown as fingerprints only) |
| `remoted reload` | Validate and hot-reload config in the running daemon (within seconds, no disconnect) |
| `remoted version` | Version number |

The pidfile is `C:\ProgramData\remote\remoted.pid` (written and removed by `serve`); background logs go to `logs\remoted.out.log`. Uninstall with `pwsh -File scripts\windows\uninstall.ps1 [-Purge]` (`-Purge` also deletes config and keys).

> **Do not install as a Windows service**: SYSTEM/session-0 causes black screenshots, unreadable clipboard, and wrong drive letters/PATH. It must run in the interactive session — hence the logon-triggered scheduled task in `install.ps1`. Consequently: **being unreachable between boot and user login is expected, not a fault**.

## Client usage (on the controlling machine)

```bash
# Certificate mode (recommended): signed by local private key, no password
remote keygen                                                # one-time: generate this machine's identity key
remote use --addr 192.0.2.95:9135 --host WINHOST01 --cert C:\Users\you\.remote\ai1.cert
remote login --save                                          # no credentials needed afterwards
remote run 'Get-Location' --cwd D:\code\myproject

# Shared-key mode: one key per machine
remote use --addr 192.0.2.95:9135 --host WINHOST01   # one-time: store non-secret defaults
REMOTE_KEY=<machine key> remote login --save                 # log in and cache the session
```

Full command reference and AI agent operating rules: [skills/remote/SKILL.md](skills/remote/SKILL.md).

## Beyond the LAN: SSH reverse tunnel

When the controlled machine is not on your subnet (another office, home, behind NAT), have **it** open an SSH reverse tunnel to a machine you can log into, then connect from the client to that machine's loopback port:

```powershell
# On the controlled machine: forward its 9135 to the controlling machine's 127.0.0.1:19135
ssh -N -T -R 19135:127.0.0.1:9135 <user>@<controlling-host> -o ExitOnForwardFailure=yes
```

```bash
# On the controlling machine: point the profile at loopback; every command works as before
remote server add <name> --addr 127.0.0.1:19135 --host <controlled-host>
```

No change to `remoted` and no new version needed — the source address seen by the server is `127.0.0.1`, indistinguishable from a local connection. Credentials are unchanged. The trade-off: all three source checks (firewall, IP allowlist, MAC binding, plus token IP binding) collapse to "everything is 127.0.0.1", so the per-request Ed25519 signature does the real work. In exchange, transport changes from plaintext HTTP to encrypted SSH. Full steps and security trade-offs: [skills/remote/references/tunnel.md](skills/remote/references/tunnel.md).

## Build

Requires Go (standard library only, no cgo). **Build on any machine** — the output is two independent windows/amd64 single-file binaries; copy them over and run. Neither machine needs Go installed.

```powershell
go build -o remoted.exe ./cmd/remoted   # server → copy to the controlled machine
go build -o remote.exe  ./cmd/remote    # client → put on the controlling machine's PATH
```

Cross-compiling from Linux/macOS works too: `GOOS=windows GOARCH=amd64 go build ./cmd/remote`. Bundled scripts: `pwsh -File build.ps1` (build only) and `pwsh -File deploy.ps1` (build + overwrite the locally installed remoted + restart; use on the controlled machine only).

Version resources (embedded in the exe to lower antivirus false positives) are committed and picked up automatically by `go build`; regenerate them only after editing `cmd/*/winres/winres.json`.

## Tests

Pure logic unit tests (no daemon or desktop required) — run them before and after adding features to catch regressions:

```powershell
go test ./...
```

Coverage: signature/verification and token derivation, Ed25519 identity and certificates, full certificate-login chain, end-to-end flows, signing key persistence, authentication (time window / nonce replay protection / token IP binding / sliding expiry), file lease locks, IP rules, run helpers, encoding detection, line slicing, and session serialization.

## Endpoints

| Endpoint | Purpose |
|---|---|
| `GET /ping` | Identity/version (unsigned for allowlisted sources; used by watchdog and identity checks) |
| `POST /login` | Certificate or shared-key signature → session token |
| `POST /logout` | Revoke token |
| `POST /run` | Execute a command (sync / `async` to start a job) |
| `GET/DELETE /jobs/{id}` | Poll incremental output / kill a job |
| `GET /fs/ls,stat,cat,download` `POST /fs/grep,lines,edit,upload` | File operations (`lines` supports head/tail/range) |
| `POST /fs/upload-stream` | Streaming upload: signature covers the digest in the request header; bytes are written to a temp file and renamed only when the digest matches |
| `POST /lock,/lock/renew,/unlock` `GET /locks` | File lease locks |
| `POST /fs/commit` | Write-back with lock, baseline, and integrity checks |
| `GET /shot` `GET /clip` `GET /clip/image` | Screenshot / clipboard |

## Documentation

- [AI agent operating rules](skills/remote/SKILL.md)
- References in `skills/remote/references/`: `client-setup.md`, `commands.md`, `auth.md`, `locking.md`, `grep-usage.md`, `run-shell.md`, `tunnel.md`, `token-saving.md`, `troubleshooting.md`, `install-server.md`

## Status

- ✅ v1 authentication + `run` (sync, timeout with process-tree kill, exit code passthrough, UTF-8 Chinese)
- ✅ v2 file `ls/cat/grep/edit/push/pull` (encoding detection on cat, atomic edit with unique-match guard, SHA256 on transfers)
- ✅ v3 job model (`--async` / `wait` / `job` / `jobkill`, incremental output, process-tree kill)
- ✅ v5 file lease locks (`checkout`/`checkin`/`lock`/`unlock`/`renew`/`locks`): non-blocking try-lock, TTL + renewal, fencing tokens, write-back baseline checks; structurally deadlock-free
- ✅ Certificate authentication (Ed25519): private key never leaves the client, server stores only public keys, strict source MAC verification, separate `cert_expired` status; shared-key mode remains supported
- ✅ Screenshot / clipboard: `shot` (multi-monitor / `--primary`), `grab` (text / files / images)
- ⏭️ MCP frontend (reusing `internal/client`, planned)

## License

MIT — the same license DeepSeek uses for its code repositories. See [LICENSE](LICENSE). © 2026 kingstarer
