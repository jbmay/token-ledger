# Token Ledger

A lightweight, security-first centralized LLM token consumption & subscription ROI tracker with outbound-only collector plugins for Antigravity (**CLI**, **Desktop**, and **IDE** on Linux, macOS, and Windows) and **OpenAI Codex CLI**.

## Architecture & Security Principles

- **Zero inbound ports on dev hosts:** Hosts only make outbound HTTPS `POST` requests to `/api/v1/usage/batch` using scoped, write-only bearer API tokens.
- **No prompts, code, or paths leave hosts:** Collectors extract strictly numeric token counts (`input_tokens`, `cache_read_tokens`, `cache_write_tokens`, `output_tokens`, `thinking_tokens`), model slugs, timestamps, and an optional repo folder basename (`send_project_name`). The server enforces `DisallowUnknownFields()` and strict regex validation on all ingest payloads.
- **Scoped auth separation:**
  - **Ingest tokens** (`tl_live_...`, stored SHA-256 hashed) are strictly write-only (`POST /api/v1/usage/batch` & `GET /api/v1/collector/ping`) and are rejected on all dashboard/admin endpoints.
  - **Web UI & Admin** uses Argon2id password login + `HttpOnly` server-side session cookies, with **optional OIDC (Authorization Code + PKCE)** and explicit email/subject allowlists.
- **Dual database support:** Pure-Go SQLite (WAL mode, zero CGO) for local dev/testing, and PostgreSQL (`pgx`) for Kubernetes production.
- **Zero-Node embedded Web UI:** Single static Go binary with embedded vanilla ES modules and crisp pure-SVG charts (`embed.FS`).
- **Dynamic valuation & ROI:** Effective-dated USD per 1M token model rate cards (customizable per model or credit-equivalent rate), compared against tracked monthly subscriptions across billing cycles or custom date ranges.

## Quick Start (Local Dev)

```bash
# 1. Start the server with local SQLite
ADMIN_PASSWORD='change-me' \
DATABASE_URL='./data/token-ledger.db' \
LISTEN_ADDR='127.0.0.1:8080' \
go run ./cmd/token-ledger-server
```

Open `http://127.0.0.1:8080`, log in with `admin` / `change-me`:
1. Go to **Subscriptions** and add your monthly subscription(s) (cost + billing cycle day).
2. Go to **API Tokens** and mint a write-only collector token.
3. Configure and run the collector on your machine:

```bash
go build -o ./bin/token-ledger-collector ./cmd/token-ledger-collector

# For local HTTP dev only, pass --allow-insecure-http
./bin/token-ledger-collector init \
  --url http://127.0.0.1:8080 \
  --api-key tl_live_... \
  --allow-insecure-http

./bin/token-ledger-collector test
./bin/token-ledger-collector backfill
```

## Installing the Antigravity (`agy`) Plugin

`hooks.json` executes `token-ledger-collector hook --harness agy` directly so it runs cleanly under both Unix shells (`sh -c`) and Windows Antigravity Desktop (`cmd /c`). That means `token-ledger-collector` (`token-ledger-collector.exe` on Windows) must be on your `PATH`.

### Linux & macOS (`agy-cli`, `agy-desktop`, `agy-ide`)

1. Install `token-ledger-collector` onto your `PATH` (from [GitHub Releases](https://github.com/jbmay/token-ledger/releases), `~/.local/bin`, Nix / Home Manager `nix profile install .#token-ledger-collector`, or `go install ./cmd/token-ledger-collector`).
2. Either run the interactive setup wizard (`token-ledger-collector setup`) **or** configure manually (`~/.config/token-ledger/config.json`, `0600` perms, supporting `api_key_file` for `sops-nix`/`agenix` and optional `ca_cert_file` for internal Kubernetes PKI). In the Web UI, an API token with harness blank (`any`) or `agy` permits events from `agy-cli`, `agy-desktop`, and `agy-ide`:
   ```bash
   token-ledger-collector init \
     --url https://usage.example.com \
     --api-key-file /run/secrets/token-ledger-key \
     --ca-cert /etc/ssl/certs/internal-ca.pem
   ```
3. Install the embedded Antigravity plugin (no `git clone` needed, or use `agy plugin install ./plugins/agy-usage-tracker` from a clone):
   ```bash
   token-ledger-collector install-plugin
   ```

### Windows (Antigravity Desktop)

1. Download **`token-ledger-setup-windows-amd64.exe`** (or `token-ledger-setup-windows-arm64.exe` on Windows on ARM) from the latest [GitHub Release](https://github.com/jbmay/token-ledger/releases).
2. Double-click the downloaded `.exe` (if Windows Defender SmartScreen prompts because the binary is unsigned, click **More info** -> **Run anyway**). Your browser will open the local **Token Ledger Setup** wizard (`127.0.0.1`), which:
   - Installs `token-ledger-collector.exe` to `%LOCALAPPDATA%\Programs\token-ledger` and adds it to your User `PATH`.
   - Stages the bundled `agy-usage-tracker` plugin into `%USERPROFILE%\.gemini\config\plugins\agy-usage-tracker` (native desktop discovery path).
   - Registers **Token Ledger Collector** under Windows **Apps & Features / Installed Apps** so it can be cleanly modified or uninstalled later.
   - Tests connectivity with your Server URL + write-only API key, saves `%APPDATA%\token-ledger\config.json`, and imports historical sessions.
3. Restart **Antigravity Desktop** — `agy-usage-tracker` will appear under **Customizations -> Installed**.

<details>
<summary>Alternative: PowerShell script or build from source</summary>

1. Cross-compile the Windows collector binary into `./dist/` (or build via Nix with `nix build .#token-ledger-setup-windows`):
   ```bash
   CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o ./dist/token-ledger-setup-windows-amd64.exe ./cmd/token-ledger-collector
   ```
2. Run the PowerShell installer on the Windows machine:
   ```powershell
   powershell -ExecutionPolicy Bypass -File .\plugins\agy-usage-tracker\scripts\install-windows.ps1 `
     -BinaryPath .\dist\token-ledger-collector-windows-amd64.exe `
     -ServerUrl https://usage.example.com `
     -ApiKey tl_live_...
   ```

</details>

The `Stop` hook immediately returns `{}` to Antigravity, inspects `transcriptPath` to detect whether the session belongs to `agy-desktop` (`.gemini/antigravity`), `agy-cli` (`.gemini/antigravity-cli`), or `agy-ide` (`.gemini/antigravity-ide`), and spawns a detached background `sync` process that sweeps `transcript.jsonl` (and `transcript_full.jsonl` fallback), including root sessions, subagents, and `CHECKPOINT` compaction steps.

## Installing the Codex CLI Plugin

`token-ledger-collector` natively supports **OpenAI Codex CLI** (`~/.codex/sessions/**/rollout-*.jsonl`) using incremental byte-offset cursors, handling both modern `token_usage_record` events and legacy deduplicated `event_msg:token_count` events while normalizing `input_tokens - cached_input_tokens` so cached tokens are never double-billed.

1. Register this repository as a local Codex marketplace and add the plugin:
   ```bash
   codex plugin marketplace add /path/to/token-ledger
   codex plugin add codex-usage-tracker@token-ledger
   ```
2. Install [plugins/codex-usage-tracker/hooks/hooks.json](plugins/codex-usage-tracker/hooks/hooks.json) into `~/.codex/hooks.json` (or configure `notify = ["token-ledger-collector", "hook", "--harness", "codex-cli"]` in `~/.codex/config.toml`), and review/trust it via `/hooks` in Codex.
3. Backfill your existing Codex sessions:
   ```bash
   token-ledger-collector backfill --harness codex-cli
   ```
   *(If you use separate harness-scoped API tokens instead of a shared host token, add a `"harnesses": {"codex-cli": {"api_key_file": "..."}}` block to `~/.config/token-ledger/config.json`.)*

## Deploying on Kubernetes (Helm)

Build and push the minimal distroless container image:
```bash
docker build -t ghcr.io/jbmay/token-ledger:0.1.0 .
```

Generate an Argon2id password hash for your Kubernetes Secret:
```bash
token-ledger-server hash-password --password 'your-strong-password'
```

Deploy with PostgreSQL (recommended):
```bash
helm upgrade --install token-ledger ./charts/token-ledger \
  --namespace token-ledger --create-namespace \
  --set database.existingSecret=token-ledger-db \
  --set auth.existingSecret=token-ledger-auth \
  --set ingress.enabled=true \
  --set ingress.hosts[0].host=usage.example.com
```

Or deploy single-replica with SQLite on a PVC:
```bash
helm upgrade --install token-ledger ./charts/token-ledger \
  --namespace token-ledger --create-namespace \
  --set persistence.enabled=true \
  --set auth.adminPasswordHash='argon2id$...'
```

### Optional OIDC Configuration

Set these values in Helm (or environment variables) alongside your built-in admin credentials:
- `OIDC_ISSUER_URL` (e.g. `https://auth.example.com/application/o/token-ledger/`)
- `OIDC_CLIENT_ID` & `OIDC_CLIENT_SECRET` (or `OIDC_CLIENT_SECRET_FILE`)
- `OIDC_REDIRECT_URL` (e.g. `https://usage.example.com/auth/oidc/callback`)
- `OIDC_ALLOWED_EMAILS` and/or `OIDC_ALLOWED_SUBS` (fail-closed unless explicitly allowlisted or `OIDC_ALLOW_ANY_USER=true`)
- `APP_SECRET` (recommended when running multiple replicas so OIDC PKCE state cookies verify across pods)

## Multi-Harness Ingest API

Any harness (Claude Code, Codex CLI, OpenCode, Antigravity Desktop/IDE, custom scripts) can push batches to `POST /api/v1/usage/batch` with `Authorization: Bearer tl_live_...`:

```json
{
  "events": [
    {
      "harness": "claude-code",
      "host_id": "workstation",
      "session_id": "session-uuid",
      "step_id": "msg_01abc",
      "step_type": "PLANNER_RESPONSE",
      "timestamp": "2026-11-26T16:40:00Z",
      "model": "claude-opus-4-6",
      "project": "my-repo",
      "input_tokens": 12400,
      "cache_read_tokens": 98000,
      "cache_write_tokens": 4200,
      "output_tokens": 2150,
      "thinking_tokens": 1800
    }
  ]
}
```

Events are idempotently upserted on `(harness, session_id, step_id)`.

## Subscription ROI & Public Pricing Catalogs

- **Harness-Scoped Subscriptions & Consumption Usage:** Set a subscription's **Harness Scope** in the **Subscriptions** tab (for example `agy` to cover `agy-cli`, `agy-desktop`, and `agy-ide`, or comma-separated harness names). Usage from unsubscribed harnesses (such as pay-as-you-go / work-plan `codex-cli` consumption) remains visible in Estimated Value and harness breakdowns, while **Net Value / ROI** only compares active subscription cost against usage actually covered by a subscription.
- **Public Pricing Catalog Sync:** In the **Pricing & Rates** tab (or the unpriced-models banner), click **Sync Public Catalog** to preview and import rates from `models.dev`, Antigravity Usage Monitor (`pricing-catalog.json`), LiteLLM, or OpenRouter without overwriting manual rates unless you choose `update_changed` (which records a new effective date for today).
- **Optional Scheduled Server Sync:** Set `PRICING_SYNC_SOURCES` on `token-ledger-server` (for example `models.dev,antigravity`) to sync automatically in the background (disabled by default):
  - `PRICING_SYNC_SOURCES`: comma-separated source IDs (`models.dev`, `antigravity`, `litellm`, `openrouter`)
  - `PRICING_SYNC_INTERVAL`: refresh interval (default `24h`, minimum `15m`)
  - `PRICING_SYNC_SCOPE`: `used` (default), `major`, or `all`
  - `PRICING_SYNC_MODE`: `add_missing` (default) or `update_changed`

## Local Development (`maru`)

This repository includes a [Maru Runner](https://github.com/defenseunicorns/maru-runner) task file ([tasks.yaml](tasks.yaml)) for building components, running checks, and running the app locally:

```bash
# List all available tasks
maru run --list

# Run vet (host + Windows collector), Go tests, Helm lint/template, and plugin validation
maru run check

# Build server, collector, Windows executables, and Helm chart archive
maru run build

# Start token-ledger-server locally with SQLite + automatic hot reload (HTML/CSS/JS live reload + Go rebuild/restart)
maru run dev

# Override dev variables if needed (pass DEV_HOT_RELOAD=false to disable hot reload)
maru run dev --set DEV_LISTEN_ADDR=127.0.0.1:9090 --set DEV_DB_PATH=./data/custom.db
```

Additional helper tasks include `maru run build-release-binaries`, `maru run build-nix`, `maru run build-image`, `maru run install-local`, `maru run dev-collector-status`, `maru run dev-collector-sync`, and `maru run clean`.

## Releases & Dependency Automation

- **CI ([.github/workflows/ci.yml](.github/workflows/ci.yml)):** Runs `go vet` (host + Windows collector), `go test -race`, multi-OS cross-compilation checks, `helm lint`/`helm template`, Docker Buildx verification, and JSON manifest validation on pushes to `main` and pull requests.
- **Renovate ([renovate.json](renovate.json)):** Tracks `gomod` (with `gomodTidy`), `dockerfile`, `github-actions` (pinned digests), and `nix` flake inputs.
- **Release Please ([release-please-config.json](release-please-config.json) & [.release-please-manifest.json](.release-please-manifest.json)):** Uses Conventional Commits on `main` to maintain release PRs, `CHANGELOG.md`, `charts/token-ledger/Chart.yaml`, `flake.nix`, and plugin manifests (`plugins/agy-usage-tracker/plugin.json`, `plugins/codex-usage-tracker/.codex-plugin/plugin.json`).
  - *Repository setting required:* Enable **Settings -> Actions -> General -> Allow GitHub Actions to create and approve pull requests** in GitHub so Release Please can open release PRs.
- **Automated Release Publishing ([.github/workflows/release-please.yml](.github/workflows/release-please.yml) -> [.github/workflows/publish-release.yml](.github/workflows/publish-release.yml)):** When Release Please creates a release, the chained publish workflow uploads:
  - Cross-compiled `token-ledger-collector` (`linux/{amd64,arm64}`, `darwin/{amd64,arm64}`, `windows/{amd64,arm64}`), single-EXE Windows installers (`token-ledger-setup-windows-{amd64,arm64}.exe`), `token-ledger-server` (`linux/{amd64,arm64}`, `darwin/{amd64,arm64}`) binaries, `agy-usage-tracker` (`.tar.gz`, `.zip`), `codex-usage-tracker` (`.tar.gz`), and `SHA256SUMS.txt` to the GitHub Release;
  - Multi-arch container image (`linux/amd64`, `linux/arm64`) pushed to `ghcr.io/<owner>/token-ledger`;
  - Packaged Helm chart pushed to `oci://ghcr.io/<owner>/charts/token-ledger` and attached as a `.tgz` asset on the GitHub Release.

## Screenshot

![Token Ledger main dashboard](assets/ledger-dashboard.png)

