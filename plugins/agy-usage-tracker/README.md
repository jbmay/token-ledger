# `agy-usage-tracker` Plugin

Lightweight, outbound-only Antigravity plugin supporting **Antigravity CLI (`agy-cli`)**, **Antigravity Desktop (`agy-desktop`)**, and **Antigravity IDE (`agy-ide`)** across Linux, macOS, and Windows.

It forwards **numeric token counts only** (never prompts, source code, tool arguments, or full paths) to your centralized `token-ledger` server after each agent turn.

> [!NOTE]
> `hooks.json` invokes `token-ledger-collector hook --harness agy` directly so the same command works on both Unix (`sh -c`) and Windows (`cmd /c`). Ensure `token-ledger-collector` (or `token-ledger-collector.exe`) is available on `PATH` for interactive and non-interactive/desktop sessions.

## Linux & macOS Install

1. Install the `token-ledger-collector` binary onto your `PATH` (from GitHub Releases, `~/.local/bin`, Nix / Home Manager, or `nix profile install .#token-ledger-collector`).
2. Run `token-ledger-collector setup` for an interactive browser setup wizard, **or** configure via CLI:
   ```bash
   token-ledger-collector init \
     --url https://usage.example.com \
     --api-key-file /run/secrets/token-ledger-api-key \
     --send-project-name=true
   token-ledger-collector test
   token-ledger-collector backfill --harness agy
   ```
   *(Or pass `--api-key tl_live_...` directly.)*
3. Stage the embedded plugin (no `git clone` needed, or use `agy plugin install ./plugins/agy-usage-tracker` from a clone):
   ```bash
   token-ledger-collector install-plugin
   ```

## Windows (Antigravity Desktop) Install

1. Download **`token-ledger-setup-windows-amd64.exe`** (or `token-ledger-setup-windows-arm64.exe` on ARM64 Windows) from GitHub Releases and double-click it.
   *(If Windows Defender SmartScreen appears because the release binary is unsigned, click **More info** -> **Run anyway**.)*
2. Your browser will open the local **Token Ledger Setup** wizard (`127.0.0.1`):
   - Paste your Token Ledger Server URL and write-only API key (optional **Test Connection** check before installing).
   - Click **Install & Configure** to install `token-ledger-collector.exe` into `%LOCALAPPDATA%\Programs\token-ledger`, add it to User `PATH`, stage `agy-usage-tracker` into `%USERPROFILE%\.gemini\config\plugins\agy-usage-tracker`, register a per-user Windows **Installed Apps** uninstaller, save `%APPDATA%\token-ledger\config.json`, and backfill historical Antigravity logs.
3. Restart **Antigravity Desktop** so `agy-usage-tracker` appears under **Customizations -> Installed** and hooks pick up the updated `PATH`.

<details>
<summary>Alternative: PowerShell script or manual build</summary>

1. Cross-compile or build `token-ledger-collector.exe`:
   ```bash
   CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o ./dist/token-ledger-collector-windows-amd64.exe ./cmd/token-ledger-collector
   ```
2. Run the PowerShell installer:
   ```powershell
   powershell -ExecutionPolicy Bypass -File .\plugins\agy-usage-tracker\scripts\install-windows.ps1 `
     -BinaryPath .\dist\token-ledger-collector-windows-amd64.exe `
     -ServerUrl https://usage.example.com `
     -ApiKey tl_live_...
   ```

</details>
