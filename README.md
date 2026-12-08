# she11

High-performance SSH alternative for humans and AI agents. QUIC-first transport, sessions that survive network drops, and a built-in MCP server - AI drives your Windows/Linux fleet as directly as you do from the CLI.

## Architecture

```text
commander (operator console: CLI + MCP server)
    │  pure outbound; never accepts inbound connections
    ▼
relay / server (authenticated rendezvous plane)
    │  multiple relays are merged into one deduplicated fleet view
    ▼
client (agent on each managed machine: Windows / POSIX)
```

The commander connects to configured relays and drives registered devices through a machine-readable tool surface. UDP (QUIC) is preferred, with TLS/TCP fallback. Sessions are bound to the relay that accepted them; a submitted command is never replayed on another relay after a network failure.

## Capabilities

- **AI-native control**: a built-in MCP server (JSON-RPC 2.0, stdio or loopback HTTP) exposing 17 tools - `check_server`, `list_client`, `exec`, `start_shell`, `shell_write`, `shell_read`, `shell_close`, `file_get`, `file_put`, `file_stat`, `file_list`, `file_read`, `file_delete`, `file_mkdir`, `file_rename`, `file_copy`, `file_move`. The last five operate on the client's own filesystem (no download); destinations are refused when they already exist unless `overwrite` is set. CLI equivalents: `rm`, `md`, `rn`, `cp`, `mv`. All results carry `structuredContent` when a tool produces one.
- **Per-call relay selection**: CLI `--server PASS:ADDR` and the MCP tools' optional `server` argument (a `[[server]]` name, its addr, or `PASS:ADDR`) choose which relay carries a call; `[general] server` sets the default. Omitted means every configured relay in config order.
- **Relay-streamed file transfer**: `commander download` / `commander upload` move a single file or a whole directory. Directories are streamed as a tar container and extracted while they arrive; `--compress zstd|gzip` is optional. Every transfer is SHA-256 verified and committed atomically, with `--overwrite` merging into an existing destination. `--rate BYTES` caps one transfer's bandwidth in bytes per second (0 = unlimited).
- **One-shot exec**: stateless command execution in a fresh process, with real stdout/stderr separation (`exec_pipe`), optional `cwd`/`env`, forced PTY, output budgets, and explicit retry semantics.
- **Persistent interactive sessions**: PTY shells with incremental reads, raw byte input, Ctrl-C, and shell-integration completion markers.
- **Human CLI**: relay health probe, merged fleet roster, one-shot exec, and interactive shells with aligned pipe-separated tables.
- **Local WebUI**: `commander --webui` serves an embedded, single-file frontend on `127.0.0.1` only - relay management, alias memory, xterm.js PTY sessions, and remote file browse/transfer. It uses its own `she11_webui.json` next to the executable and never touches the commander TOML; frontend assets (including xterm.js) are compiled into the binary.
- **Cross-platform**: Windows and POSIX clients; `pwsh` / `powershell` / `cmd` / `fish` / `zsh` / `bash` / `sh` / `default`.
- **Honest failure model**: tool errors, execution state, and process exit codes are reported independently. Only `not_started` is safe to retry.

Full tool reference, error vocabulary, and verified integration notes: [`doc/she11_commander_skill.md`](doc/she11_commander_skill.md).

## File transfer

```powershell
# Pull a remote file (LOCAL defaults to the remote base name)
./commander download <client-id> /var/log/app.log ./app.log

# Pull a directory, compressed on the wire
./commander download --compress zstd <client-id> /var/log ./logs

# Push a directory: the remote path becomes the directory name
./commander upload --compress zstd --overwrite <client-id> ./build /opt/app/release

# Cap this transfer at 1 MiB/s so it cannot saturate the link
./commander download --rate 1048576 <client-id> /var/backups/disk.img ./disk.img
```

A directory is always a tar stream (archiving gives the stream file boundaries); compression is optional. Transfers are integrity-checked end to end with SHA-256 and committed with a temporary file + rename. `--overwrite` merges files and never deletes destination-only files. Limits and defaults live in `[transfer]` in `she11_commander.toml` (`max_size`, `rate`, `idle_timeout`, ...). For zstd, `[transfer] zstd_level = "fastest|default|better|best"` selects the encoder preset (default = "default", roughly native zstd level 3; "better" ≈ level 7-8 at 2-3x CPU). It applies only when `compress = "zstd"` and is read from the config, not a CLI flag.

The MCP `file_get` / `file_put` tools use the same transfer engine, but `local_path` is on the filesystem of the machine **running the commander/MCP server** - not on the AI caller's host. They are designed for a **local AI sharing that filesystem**; a remote MCP caller must stage files on the commander host first. `remote_path` is always on the target client.

`file_stat`, `file_list` and `file_read` are the AI-first companions: they take only a client id and a **remote** path, return structured metadata/content directly (with pagination for listings and text/base64 detection for reads), and need no local staging or shell. They require the client's `file_inspect` capability and a relay advertising `file_transfer`.

## Build

The build script injects deployment values (pinned server certificate, fleet magic, relay endpoints) into `src/shared/gen/config_gen.go` at compile time.

```powershell
# 1. Generate your own pinned keypair (never reuse the committed test keys)
python builder.py gencert --out config/server.crt --key config/server.key

# 2. Build commander (Windows / amd64)
python builder.py commander --target windows -a amd64 --server-cert config/server.crt -o bin/commander.exe

# client and server are built the same way
python builder.py client --target linux -a amd64 --server-cert config/server.crt --magic "0000000000000000" --udp-server-list "relay.example.com:2077" --ip-protocol prefer-ipv4 -o bin/client
python builder.py server --target linux -a amd64 -o bin/server

# Termux / Android: pin resolvers at build time so relay hostnames resolve
python builder.py commander --target linux -a arm64 --server-cert config/server.crt --dns "223.5.5.5,119.29.29.29" -o bin/commander
```

`--dns` / `--doh` (plus `--dns-timeout` and `--allow-dns-fallback`) are available for both `client` and `commander`. Go's resolver cannot use Android's netd; a Termux binary built without an explicit resolver can only reach relays addressed by IP literal.

Run `python builder.py --help` for all roles and options.

For a plain `go build ./...` without the build script, copy `src/shared/gen/config_gen.go.example` to `src/shared/gen/config_gen.go` and replace its placeholder values. The generated file is gitignored - it carries production endpoints and must never be committed.

## Quick start

1. Edit `config/she11_server.toml` (listen planes, `magic_list`, and the `[[auth.commander]]` password list - one password with a UTF-8 alias per operator) and start the relay.
2. Edit `config/she11_commander.toml` with your relay's commander-plane address and password, then place it next to the commander binary (or pass `-c`). Set `[general] ip_protocol` (or pass `--ip-protocol`) to force or prefer IPv4/IPv6 for commander-to-relay connections; `auto` keeps the OS/library default.
3. Verify the fleet:

```powershell
./commander.exe --check-server
./commander.exe --list-client
```

4. For AI control, start the MCP server:

```powershell
./commander.exe -c she11_commander.toml --mcp stdio
```

## Security notes

- `config/server.key` (production private key), live/deployed TOML configs, `bin/`, and the generated `config_gen.go` are gitignored. Keep them off version control.
- `config/server_test.crt` / `config/server_test.key` are a freshly generated, self-signed **test-only** Ed25519 keypair shipped for local development and examples. They are not used by any real deployment and grant no access to a production fleet.
- Relay configs in `config/` are templates with placeholder addresses and `CHANGE-ME` passwords. Replace them before deploying.
- MCP HTTP is plain HTTP: bind to loopback or front it with TLS; never expose it directly to the internet.
- When `[log] folder` is set, `shell_dump/` records every byte typed into a shell, including secrets. Completed days are compressed into `shell_dump/archive/shell_dump_YYYY-MM-DD.tar.gz` and the raw files are removed (`dump_archive = true`, the default); set `dump_archive = false` to keep them.

## Tests

```powershell
go test ./src/...
```

## License

MIT - see [LICENSE](LICENSE).
