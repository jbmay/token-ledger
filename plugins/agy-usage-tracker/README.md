# `agy-usage-tracker` Plugin

Lightweight, outbound-only Antigravity plugin supporting **Antigravity CLI (`agy-cli`)**, **Antigravity Desktop (`agy-desktop`)**, and **Antigravity IDE (`agy-ide`)** across Linux, macOS, and Windows.

It forwards **numeric token counts only** (never prompts, source code, tool arguments, or full paths) to your centralized `token-ledger` server after each agent turn.

> [!NOTE]
> `hooks.json` invokes `token-ledger-collector hook --harness agy` directly so the same command works on both Unix (`sh -c`) and Windows (`cmd /c`). Ensure `token-ledger-collector` (or `token-ledger-collector.exe`) is available on `PATH` for interactive and non-interactive/desktop sessions.

## Linux & macOS Install

1. Install the `token-ledger-collector` binary onto your `PATH` (for example `~/.local/bin`, Nix / Home Manager, or `nix profile install .#token-ledger-collector`):
   ```bash
   nix profile install .#token-ledger-collector
   ```
2. Configure the collector (`~/.config/token-ledger/config.json`, `0600`) with a write-only API token created in the `token-ledger` Web UI (leave harness blank for any, or set harness to `agy` to allow `agy-cli`, `agy-desktop`, and `agy-ide`):
   ```bash
   token-ledger-collector init \
     --url https://usage.example.com \
     --api-key-file /run/secrets/token-ledger-api-key \
     --send-project-name=true
   ```
   *(Or pass `--api-key tl_live_...` directly.)*
3. Verify connectivity and import existing historical sessions across Antigravity products:
   ```bash
   token-ledger-collector test
   token-ledger-collector backfill --harness agy
   ```
4. Validate and register the plugin in `agy`:
   ```bash
   agy plugin validate --strict ./plugins/agy-usage-tracker
   agy plugin install ./plugins/agy-usage-tracker
   ```

## Windows (Antigravity Desktop) Install

1. Cross-compile `token-ledger-collector-windows-amd64.exe` (or `arm64.exe`) from a Linux/macOS build host, or build via Nix:
   ```bash
   # Using Go:
   CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o ./dist/token-ledger-collector-windows-amd64.exe ./cmd/token-ledger-collector

   # Or using Nix:
   nix build .#token-ledger-collector-windows
   ```
2. On Windows, run the installer script in PowerShell (passes optional flags to initialize config in `%APPDATA%\token-ledger\config.json`, verify connectivity, and backfill `%USERPROFILE%\.gemini\antigravity`):
   ```powershell
   powershell -ExecutionPolicy Bypass -File .\plugins\agy-usage-tracker\scripts\install-windows.ps1 `
     -BinaryPath .\dist\token-ledger-collector-windows-amd64.exe `
     -ServerUrl https://usage.example.com `
     -ApiKey tl_live_...
   ```
   What the installer does:
   - Installs `token-ledger-collector.exe` to `%LOCALAPPDATA%\Programs\token-ledger` and adds it to your User `PATH`.
   - Copies the `agy-usage-tracker` plugin files into `%USERPROFILE%\.gemini\config\plugins\agy-usage-tracker`.
   - Runs `init --harness agy`, `test`, and `backfill --harness agy` when `-ServerUrl` and `-ApiKey` (or `-ApiKeyFile`) are supplied.
3. Restart Antigravity Desktop so the updated User `PATH` and plugin hooks take effect.
