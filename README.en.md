# Capy2Api

English | [简体中文](./README.md)

Capy2Api exposes Capy web accounts through an OpenAI-compatible API for external applications. It imports a Capy browser login state, synchronizes the account's organization, paired devices, model catalog, billing, and usage, and provides dashboards for accounts, API keys, model routing, and token usage.

## Security Warning

> [!WARNING]
> This project is intended for use only in trusted network environments. Before deploying or using it, carefully assess the following security risks:

- **Plain HTTP by default**: Capy2Api does not provide TLS. Prompts, source code, responses, and API keys may be transmitted in plain text between clients and the service. The default listen address, `:9487`, may also expose the service to other devices on the same network. For anything beyond local-only use, you must configure an HTTPS reverse proxy, a firewall, and strict access controls.
- **Insecure default administrator password**: The initial administrator password is `capy2api`. Although the OpenAI-compatible API requires a generated API key, anyone who can reach the service and knows the default password may access the management console. Change the password immediately after the first login and protect all issued API keys.
- **Sensitive local data**: Capy `__client` cookies and session IDs are encrypted at rest with AES-256-GCM, API keys are stored as SHA-256 digests, and the administrator password is stored as a bcrypt hash. However, `config.json` still contains the `encryption_key`. Any process or user with access to both `config.json` and `data/` can decrypt the stored Capy login state. Restrict access to these files and back them up together securely.
- **Audit logs may contain request content**: The SQLite database records request and response bodies when audit debug mode is enabled, and always records upstream error responses. These records may contain prompts, source code, personal data, or other secrets. Restrict database access, limit backup scope, and clean up records according to your data-retention requirements.
- **Account jobs store plaintext passwords**: Result files under `data/account-jobs/<job_id>.json` keep each mailbox password in plaintext so you can download and migrate accounts; the device container volume also stores Capy client login state. Restrict access to these files and never commit them or share them over insecure channels.
- **Unofficial compatibility implementation**: This project calls Capy's internal web API and Clerk sign-in service. It is not an official Capy client or supported integration. Upstream protocol changes may break the service at any time, and usage may result in account restrictions or bans.

**Disclaimer**: This project is for learning and research only. It is not affiliated with or endorsed by Capy. You are responsible for evaluating the risks, complying with Capy's terms of service and applicable law, and accepting responsibility for account bans, data exposure, charges, or other losses.

**AI-generated code notice**: 100% of this project's code was written by AI. Humans only provided requirements and reviewed the result.

## Features

- Manual Capy login import: paste the `__client` cookie from a browser signed in to `https://capy.ai/new`; Capy2Api validates the Clerk session, resolves the active session, and stores the login state encrypted
- Automatic account registration: uses the JesusMail API for verification codes and a desktop Chrome instance to complete Capy sign-up, Turnstile verification, email verification, and onboarding
- Bulk credential import: paste or upload mailbox/password pairs and sign in through Clerk, then synchronize accounts without copying browser cookies
- Background account jobs: run batch registration and imports serially, stream progress, store plaintext mailbox credentials, and download JSON/CSV results; job results persist under `data/account-jobs/` and remain available after restart
- Account synchronization: reads the Capy profile, preferred organization, model catalog, paired devices, billing balance, and usage routes
- Device execution: selects a connected paired device automatically, or uses `capy_device_id` / `cloud_only` from settings; a ready-to-run device container is included so you do not need to download the Capy desktop client on the host
- OpenAI-compatible endpoints: `/v1/models`, `/v1/chat/completions`, and `/v1/responses`; `/v1/completions` and `/v1/embeddings` return `400 unsupported_endpoint`
- Streaming proxy: streams reasoning and content as SSE in real time and records input, output, cached, and reasoning tokens from Capy assistant events
- Multi-account routing: supports per-request random routing or sticky per-key, per-model account filling
- Account credential migration: exports a v2 credential bundle from Accounts and imports it on another device before synchronizing the account
- API keys: stores SHA-256 digests only and supports model allowlists, revocation, restoration, and expiration
- Management security: bcrypt password hashing, HttpOnly and SameSite sessions, login rate limiting, and AES-256-GCM encryption for stored Capy login state
- Dashboard: request trends, request counts, input/output tokens, success rate, latency, model distribution, and recent requests
- Single-binary deployment: embeds the React console in the Go service and also provides Docker and Compose configurations

### Responses API Compatibility Conversion

Capy's web API is agent-based and does not expose a native OpenAI Responses endpoint. Capy2Api converts `/v1/responses` requests to Chat Completions semantics, builds a Capy prompt, waits for the final Capy reply, and converts the buffered response or streaming SSE back to the Responses API. The response header `X-Capy2api-Responses-Compat: chat-completions` identifies requests served by this conversion.

The compatibility layer supports text, image URLs, function tools, JSON Schema, usage, and streaming events. It accepts `prompt_cache_key` but does not forward this cache-routing hint. Chat Completions cannot provide equivalent server-side state such as `store=true` or `previous_response_id`, or OpenAI built-in tools; those inputs return `400 unsupported_parameter` instead of being silently ignored.

### Capy execution model and limitations

- Each OpenAI request creates a Capy jam on the selected device and polls the jam event stream until the final `message_user` reply or an error event arrives.
- OpenAI `messages` are flattened into a single Capy prompt. System/developer messages are sent as system instructions; multi-turn conversations are rendered as a transcript. Capy agent tool calls are not exposed as OpenAI `tool_calls` in the response.
- Capy's web default is a paid cloud machine. To run on a local machine, sign in to the Capy desktop client with the same account and pair a device, or run the device container described below; the gateway then sends the paired `deviceId` with each jam. If no device is connected, the request falls back to Capy cloud and may fail with `insufficient_quota` when the account has no credits.
- Ads models (for example `deepseek/deepseek-v4.1-flash-1214-ads`) are free in supported regions. If Capy returns `region_unsupported`, configure `proxy_url` in Settings (or use environment proxy variables) so outbound requests exit from a supported region. Non-ads models require Capy credits. Proxy settings apply to gateway outbound Capy API calls; registration and sign-in should use a stable direct network for the risk-control reason noted below.
- Reasoning effort is mapped from `reasoning_effort` (Chat Completions) or `reasoning.effort` (Responses) to the model's supported efforts; unsupported values fall back to the model's default effort.

### API key routing strategies

Each API key can choose **Fill** or **Round robin** in Key Management:

- **Fill** keeps a key on one account for each model and persists the binding. It switches only when the account is disabled, invalid, or unavailable for that model. Different keys are assigned different accounts when possible, and share an account only when there are not enough eligible accounts.
- **Round robin** randomly selects an eligible account for every request and does not use bindings.

### Automatic Registration and Bulk Import

Automatic registration requires a desktop Chrome/Edge instance on a reachable host (headless embedded browsers usually cannot pass Cloudflare Turnstile), a JesusMail API key, and mailboxes that can receive verification codes.

1. Create an API key in the JesusMail dashboard, then fill in the JesusMail API URL and key under **System Settings** in Capy2Api.
2. Start a dedicated Chrome debugging instance. It uses an isolated profile and does not touch your everyday browser windows. On Windows PowerShell:

```powershell
powershell -ExecutionPolicy Bypass -File scripts/start-gateway-browser.ps1
```

The helper starts Chrome remote debugging on port `9340` and a TCP relay on `9338` for a Docker-hosted gateway. If the gateway runs directly on the host, set `browser_remote_url` to `http://127.0.0.1:9340`; if it runs in Docker, set it to `http://host.docker.internal:9338`. Alternatively, leave `browser_remote_url` empty and configure `browser_path` so the backend launches the local browser itself. On Linux, start Chrome with `--remote-debugging-port` and point `browser_remote_url` at it.
3. Open **Accounts** → **Register accounts automatically** and enter one mailbox per line (batches of 5–10 work well). The backend registers accounts serially, verifies mailbox codes, completes onboarding, and synchronizes the organization, models, and paired devices. The job view shows the plaintext mailbox and randomly generated password, with JSON/CSV download.
4. For existing credentials, use **Import mailboxes and passwords**, paste or upload lines in `email password` or `email,password` format, and let the backend sign in through Clerk and synchronize the accounts.

Job progress and results persist under `data/account-jobs/<job_id>.json` (directory mode 0700, file mode 0600). Completed jobs remain visible and downloadable after restart; jobs that were still running during a restart are marked as failed and must be resubmitted. Job files contain plaintext passwords, so protect them accordingly.

> [!IMPORTANT]
> In testing, registering or signing in through data-center proxies triggered Capy risk controls and returned `capy/AccountSuspended`. Use a stable direct network for registration, Clerk sign-in, and gateway Capy API calls when possible. If you configure `proxy_url` only for Ads model region support, keep gateway and device container egress consistent and evaluate the risk yourself. If using residential proxies, choose a fixed, clean egress.

### Device Machine (No Host Client Download)

The repository includes a device container for hosts that do not want to download the Capy desktop client. `Dockerfile.device` is based on Node + Electron/Xvfb, downloads and runs the official Capy Linux client, signs in through CDP, writes device credentials, and keeps the device tunnel online. After the account is synchronized, the gateway routes requests to that online device.

```bash
CAPY_EMAIL=your@mail CAPY_PASSWORD='your-password' \
docker compose --profile device up -d --build device
```

Windows PowerShell:

```powershell
$env:CAPY_EMAIL="your@mail"; $env:CAPY_PASSWORD="your-password"; docker compose --profile device up -d --build device
```

- Device login state lives in the `capy-device-home` volume (`/home/capy` in the container), so restarts do not require signing in again. Remove the volume and recreate the container to switch accounts.
- Set `CAPY_PROXY` when a proxy is required; it is also passed to the client launch flags.
- The device container must reach the Capy API and device tunnel. If the gateway sets `cloud_only=true`, requests ignore devices and use cloud machines.
- Confirm the account's device is online in the console before sending OpenAI requests.
- Build the device image separately with `docker build -f Dockerfile.device -t <dockerhub-user>/capy2api-device:latest .`.

## Local Development

Requires Go 1.22+ and Node.js 20+.

```bash
cd frontend
npm ci
npm run build
cd ..
go test ./...
go run .
```

Open `http://localhost:9487`. On first launch, Capy2Api creates `config.json` with a random `encryption_key` and a bcrypt hash of the default administrator password `capy2api`; change the password immediately under **System Settings** after logging in. Plaintext passwords entered through settings or a configuration reload are automatically replaced with bcrypt hashes.

You can also start with the example configuration:

```bash
cp config.example.json config.json
go run .
```

The equivalent Windows PowerShell commands are:

```powershell
Copy-Item config.example.json config.json
go run .
```

## Docker

The Compose configuration builds images locally from this repository, so no published image is required.

```bash
docker compose up -d --build
```

Open `http://localhost:9487` after the container starts. Data is stored in the local `data/` directory. After the first launch, open the console and change the default password.

Build images with custom Docker Hub names:

```bash
docker build -t <dockerhub-user>/capy2api:latest .
docker build -f Dockerfile.device -t <dockerhub-user>/capy2api-device:latest .
```

You can also set `CAPY2API_IMAGE` and `CAPY2API_DEVICE_IMAGE` to choose the image names used by `docker compose`. Start the device service with `--profile device`:

```bash
CAPY_EMAIL=your@mail CAPY_PASSWORD='your-password' docker compose --profile device up -d --build
```

For automatic registration, start the dedicated Chrome debugging bridge on the host as well:

```powershell
powershell -ExecutionPolicy Bypass -File scripts/start-gateway-browser.ps1
```

## Usage

1. Sign in to the console and open **Accounts**.
2. In a browser signed in to `https://capy.ai/new`, open DevTools → Application → Cookies → `https://capy.ai`, copy the full value of the `__client` cookie, then click **Import login state** in Accounts and paste it. A session ID is optional; Capy2Api selects the active session automatically.
3. Alternatively, skip copying cookies: use **Automatic Registration and Bulk Import** above to register mailboxes or import existing credentials directly in Accounts; completed jobs synchronize the accounts automatically.
4. To execute tasks on your own machine, sign in to the Capy desktop client with the same account and pair a device (or run the device container above), then click **Sync** in Accounts. The account row shows the organization, online devices, balance, and model count.
5. To move an account to another device, export the v2 credential JSON from Accounts and import it on the target device; the account is matched by user ID and synchronized again.
6. Open **API Keys** and create an API key for external clients. The plaintext key is displayed only once.
7. Set the client's base URL to `http://localhost:9487/v1` and use the newly created `sk-capy2-*` API key.

The exported credential file contains the Capy `__client` cookie and session ID. Transfer it only through a secure channel, protect it like a password, and delete temporary copies after import.

Python SDK example:

```python
from openai import OpenAI

client = OpenAI(
    base_url="http://localhost:9487/v1",
    api_key="sk-capy2-your-key",
)

response = client.chat.completions.create(
    model="deepseek/deepseek-v4.1-flash-1214-ads",
    messages=[{"role": "user", "content": "hello"}],
)
print(response.choices[0].message.content)
```

Streaming request:

```bash
curl http://localhost:9487/v1/chat/completions \
  -H "Authorization: Bearer sk-capy2-your-key" \
  -H "Content-Type: application/json" \
  -d '{"model":"deepseek/deepseek-v4.1-flash-1214-ads","stream":true,"messages":[{"role":"user","content":"hello"}]}'
```

## Configuration

| Field | Default | Description |
|---|---|---|
| `listen_address` | `:9487` | HTTP listen address; the `PORT` environment variable takes precedence |
| `data_path` | `data/capy2api.db` | SQLite database containing accounts, API key digests, settings, counters, and audit records |
| `admin_password` | bcrypt hash of `capy2api` | Management console password; plaintext values are automatically hashed and rewritten |
| `encryption_key` | Randomly generated on first launch | Capy login state encryption key; do not change or disclose it |
| `user_agent` | Chrome browser User-Agent | Outbound User-Agent for Clerk and Capy API requests |
| `capy_api_base_url` | `https://api.capy.ai` | Capy web API base URL |
| `clerk_api_base_url` | `https://clerk.capy.ai` | Clerk sign-in service base URL |
| `mail_api_base_url` | `https://mail.qlu.edu.kg` | JesusMail API base URL used to read mailbox verification codes during automatic registration |
| `mail_api_key` | Empty | JesusMail API key; can also be supplied through `JESUSMAIL_API_KEY` or `CAPY2API_MAIL_API_KEY`. The settings API only returns whether it is configured and never echoes the key |
| `browser_path` | Empty | Optional local Chrome/Edge/Chromium executable path; common install paths are detected automatically when empty |
| `browser_remote_url` | Empty | Optional Chrome DevTools remote debugging URL, for example `http://127.0.0.1:9340`, or `http://host.docker.internal:9338` for a Docker gateway using the host relay |
| `capy_client_id` | Randomly generated on first launch | `x-capy-client-id` header value, 16-64 characters |
| `capy_client_surface` | `web` | `x-capy-client-surface` header value |
| `capy_client_features` | `message-edit,visual,ads-models,needs-you,tolerant-models` | `x-capy-client-features` header value |
| `capy_timezone` | `Asia/Shanghai` | `x-capy-timezone` header value |
| `proxy_url` | Empty | Optional outbound proxy URL such as `http://127.0.0.1:7897`; when empty, environment proxy variables are used |
| `cloud_only` | `false` | When enabled, requests omit the paired device and use Capy cloud machines |
| `capy_device_id` | Empty | Optional device ID override; when empty, the first connected device is selected |
| `audit_debug_enabled` | `false` | Records full request/response bodies and sanitized headers when enabled |
| `audit_retention_days` | `30` | Default retention period used when manually deleting complete audit records |
| `audit_detail_retention_days` | `30` | Default retention period used when manually clearing audit bodies, headers, errors, and retry details |
| `request_timeout_seconds` | `120` | Capy jam wait timeout, from 5 to 600 seconds |

All runtime state is stored in the SQLite database at `data_path`, including accounts, API keys, model settings, and the latest 50,000 request records used for dashboard aggregation. By default only request metadata and usage are retained. Full bodies and headers are stored only when audit debug mode is enabled. Upstream responses with a non-200 status are retained regardless of that setting. Authentication, cookie, token, API key, and signature header values are redacted.

Set the `CAPY2API_REPOSITORY_URL` environment variable to a GitHub repository URL such as `https://github.com/<owner>/<repo>` to enable release update checks. When it is unset, update checks are disabled.

## Security and Operations

- Do not commit `config.json`, `data/`, or API keys. These paths are included in `.gitignore`.
- Any public deployment must sit behind an HTTPS reverse proxy and use a password other than the default administrator password.
- Back up `config.json` and `data/` together. Existing Capy login state cannot be decrypted if the `encryption_key` is lost.
- `data/account-jobs/*.json` and the device container volume contain plaintext passwords or client login state. Restrict access and avoid leaking them through logs or backups.
- Expose the dedicated browser debugging port only on localhost or a trusted network, never directly to the public internet.
- This is not an official Capy project. Before using it, confirm that your request patterns comply with your account plan and the applicable terms of service.

## Verification

```bash
go test -count=1 -cover ./...
go vet ./...
cd frontend && npm run build
```

The test suite covers Capy login validation and synchronization, credential encryption, API key digests, model routing, non-streaming and streaming Chat Completions and Responses conversion, Capy error mapping, server-side management sessions, and live configuration reloads.
