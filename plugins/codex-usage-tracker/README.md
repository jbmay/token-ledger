# `codex-usage-tracker` Plugin

Lightweight, outbound-only OpenAI Codex CLI plugin that pushes **numeric token counts only** (never prompts, code, diffs, or full filesystem paths) from `~/.codex/sessions/YYYY/MM/DD/rollout-*.jsonl` to your centralized `token-ledger` server after each turn.

## How Token Accounting Works for Codex

- Reads `token_usage_record` (modern Codex rollouts with unique `response_id` step IDs) and falls back cleanly to deduplicated `event_msg:token_count` records on older rollouts without double-counting.
- Subtracts `cached_input_tokens` (and `cache_write_input_tokens`) from `input_tokens` so cached input is priced solely at `cache_read_rate` and never double-billed as uncached input.
- Uses incremental byte-offset cursors + byte-level line filtering so multi-hundred-MB rollout files sync in milliseconds.

## Install

### 1. Install and Configure `token-ledger-collector`

Ensure `token-ledger-collector` is on your `PATH` (or `~/.local/bin`):
```bash
nix profile install .#token-ledger-collector
```

Configure `~/.config/token-ledger/config.json` (`0600`) with an unscoped host token (or a dedicated `codex-cli` override under `"harnesses": {"codex-cli": {"api_key_file": "..."}}`):
```bash
token-ledger-collector init \
  --url https://usage.example.com \
  --api-key-file /run/secrets/token-ledger-api-key \
  --harness all

token-ledger-collector test --harness codex-cli
token-ledger-collector backfill --harness codex-cli
```

### 2. Install the Codex Plugin (Marketplace)

Register this repo as a local marketplace and install the plugin:
```bash
codex plugin marketplace add /path/to/token-ledger
codex plugin add codex-usage-tracker@token-ledger
```

### 3. Enable the Codex Lifecycle Hook (`~/.codex/hooks.json`)

In Codex CLI builds where `hooks` is enabled (`stable: true`) and `plugin_hooks` is disabled/removed, install the bundled `hooks/hooks.json` directly into `~/.codex/hooks.json` (merging if you already have hooks) and approve it via `/hooks` in Codex:
```bash
cp ./plugins/codex-usage-tracker/hooks/hooks.json ~/.codex/hooks.json
```

*(Alternative: Codex also supports `notify = ["token-ledger-collector", "hook", "--harness", "codex-cli"]` in `~/.codex/config.toml`.)*
