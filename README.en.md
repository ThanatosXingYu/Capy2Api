# Capy2Api

English | [简体中文](./README.md)

Capy2Api exposes Capy web accounts through an OpenAI-compatible API for external applications. It imports a Capy browser login state, synchronizes the account's organization, paired devices, model catalog, billing, and usage, and provides dashboards for accounts, API keys, model routing, and token usage.

## Security Warning

> [!WARNING]
> This project is intended for use only in trusted network environments. Before deploying or using it, carefully assess the following security risks:

- **Plain HTTP by default**: Capy2Api does not provide TLS. Prompts, source code, responses, and API keys may be transmitted in plain text between clients and the service. The default listen address, `:9487`, may also expose the service to other devices on the same network. For anything beyond local-only use, you must configure an HTTPS reverse proxy, a firewall, and strict access controls.
- **First-visit administrator password setup**: No administrator password is configured by default. The first visit to the console requires setting an administrator password of at least 6 characters before signing in. The OpenAI-compatible API still requires a generated API key; protect the administrator password, issued API keys, and Docker Socket access.
- **Docker Socket grants host-level power**: The automatic device pool needs `/var/run/docker.sock` mounted into the gateway container so it can create and remove device containers. Anyone who compromises the gateway container or management console can control the host Docker daemon. Never expose the gateway directly to the public internet and restrict management sessions.
- **Sensitive local data**: Capy `__client` cookies, session IDs, account login passwords, and the API key plaintext retained for console re-copy are encrypted at rest with AES-256-GCM. API keys also keep a SHA-256 digest for authentication, and the administrator password is stored only as a bcrypt hash. However, `config.json` still contains the `encryption_key`. Any process or user with access to both `config.json` and `data/` can decrypt stored Capy login state, login passwords, and API key plaintext. Restrict access to these files and back them up together securely.
- **Audit logs may contain request content**: The SQLite database records request and response bodies when audit debug mode is enabled, and always records upstream error responses. These records may contain prompts, source code, personal data, or other secrets. Restrict database access, limit backup scope, and clean up records according to your data-retention requirements.
- **Account jobs and device containers store plaintext credentials**: Result files under `data/account-jobs/<job_id>.json` expose each mailbox password in plaintext when an administrator opens job details or downloads JSON/CSV, to support migration and safekeeping. Automatic device pool containers receive `CAPY_EMAIL` and `CAPY_PASSWORD` as environment variables, visible through `docker inspect` to anyone with host Docker access. Restrict task files, Docker permissions, and container volumes; never commit them or share them over insecure channels.
- **Unofficial compatibility implementation**: This project calls Capy's internal web API and Clerk sign-in service. It is not an official Capy client or supported integration. Upstream protocol changes may break the service at any time, and usage may result in account restrictions or bans.

**Disclaimer**: This project is for learning and research only. It is not affiliated with or endorsed by Capy. You are responsible for evaluating the risks, complying with Capy's terms of service and applicable law, and accepting responsibility for account bans, data exposure, charges, or other losses.

**AI-generated code notice**: 100% of this project's code was written by AI. Humans only provided requirements and reviewed the result.

## Features

- Manual Capy login import: paste the `__client` cookie from a browser signed in to `https://capy.ai/new`; Capy2Api validates the Clerk session, resolves the active session, and stores the login state encrypted
- Account management: the automatic registration button is currently a placeholder and does not start registrations; manual login import, bulk credential import, one-click refresh, and one-click deletion of banned accounts remain available
- Bulk credential import: paste or upload mailbox/password pairs and sign in through Clerk, then synchronize accounts without copying browser cookies; successful imports store the login password encrypted for the automatic device pool
- Background account jobs: task logs stay collapsed in a task list below the accounts table; expand the list, open a detail dialog with plaintext mailbox passwords, or download JSON/CSV. Results persist under `data/account-jobs/` and remain available after restart
- Account status: status column distinguishes normal, paused, error, and banned; one-click refresh updates all accounts, and one-click banned-account deletion also cleans up pooled device containers and volumes
- Account synchronization: reads the Capy profile, preferred organization, model catalog, paired devices, billing balance, and usage routes
- Automatic device pool: enabled by default with up to 3 device containers for eligible accounts that have saved login passwords; when an account is banned or becomes ineligible, its container is removed, the next eligible account is selected, and a fresh volume and device registration are created. Manual `capy_device_id`, `cloud_only`, or standalone device containers remain supported
- OpenAI-compatible endpoints: `/v1/models`, `/v1/chat/completions`, and `/v1/responses`; `/v1/completions` and `/v1/embeddings` return `400 unsupported_endpoint`
- Streaming proxy: streams reasoning and content as SSE in real time and records input, output, cached, and reasoning tokens from Capy assistant events
- Multi-account routing: supports per-request random routing or sticky per-key, per-model account filling
- Free model defaults: detects free models automatically (Ads models or models whose input and output pricing are both zero, such as the three Ads models and `particle/particle-1`), enables only free models by default, lists them first with green badges, and leaves paid models disabled but visible for manual enablement
- Account credential migration: exports a v2 credential bundle from Accounts and imports it on another device before synchronizing the account
- Key management: shows the `/v1`, `/v1/chat/completions`, `/v1/responses`, and `/v1/models` base URLs/endpoints; new keys preselect currently enabled free models, and the plaintext secret can be copied again from the key list after creation (stored with AES-256-GCM)
- API keys: keep a SHA-256 digest for authentication and support model allowlists, revocation, restoration, and expiration; keys created before this upgrade have no stored plaintext copy and must be recreated to be copyable
- Management security: first-visit password setup, bcrypt hashing, HttpOnly and SameSite sessions, login rate limiting, and AES-256-GCM encryption for Capy login state and account login passwords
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

### Account Import and Job History

The **Register automatically (placeholder)** button in **Accounts** is currently a UI placeholder and does not start registration requests. Add Capy accounts with either method below:

1. **Manual login import**: in a browser signed in to `https://capy.ai/new`, copy the full value of the `__client` cookie, then click **Import login state** in Accounts and paste it. A session ID is optional; Capy2Api selects the active session automatically.
2. **Bulk credential import**: click **Bulk import** in Accounts, then paste or upload lines in formats such as `email password`, `email,password`, or `email----password`. The backend signs in through Clerk and synchronizes the organization, models, and paired devices automatically.
3. After a successful import, the account login password is stored encrypted with AES-256-GCM in the database and is used only by the automatic device pool to create that account's device container. Accounts without a saved login password are not scheduled by the pool.
4. When synchronization or a request returns `capy/AccountSuspended`, the account is marked **Banned**. Accounts supports **Refresh all** and **Delete banned accounts**, which removes banned accounts together with their pooled device containers and volumes.

Job progress and results persist under `data/account-jobs/<job_id>.json` (directory mode 0700, file mode 0600). The task log is collapsed into a compact list on the Accounts page; expand it, open the detail dialog for plaintext mailbox passwords, or download JSON/CSV. Completed jobs remain available after restart; jobs that were still running during a restart are marked as failed and must be resubmitted. Job files contain plaintext passwords, so protect them accordingly.

> [!IMPORTANT]
> In testing, registering or signing in through data-center proxies triggered Capy risk controls and returned `capy/AccountSuspended`. Use a stable direct network for Clerk sign-in, gateway Capy API calls, and device containers when possible. If you configure `proxy_url` only for Ads model region support, keep gateway and device container egress consistent and evaluate the risk yourself. If using residential proxies, choose a fixed, clean egress.

### Automatic Device Pool and Device Containers

The automatic device pool is enabled by default with a target of 3 containers and the default image `capy2api-device:latest`. The gateway creates, starts, and cleans up device containers through the mounted Docker Socket; `docker-compose.yml` mounts `/var/run/docker.sock` into the gateway by default. If your deployment cannot mount the Docker Socket, disable the pool under **System Settings → Automatic device pool**.

- An account is eligible only when it is enabled, has status **Normal**, has an email address and organization ID, and has a decryptable saved login password (written by bulk import).
- The pool reconciles every 10 seconds and can be triggered immediately with **Refresh device pool** in Accounts. For each selected account it creates container `capy2api-device-<accountID>` and volume `capy2api-device-<accountID>-home`, labeled `capy2api.device-pool=true` and `capy2api.account-id=<accountID>`.
- Existing healthy containers are kept first; remaining slots prefer accounts without a connected device. After a container starts, the pool triggers account synchronization so the newly registered device becomes online for task routing.
- When an account is banned, deleted, disabled, or loses its login password, the pool removes its container. Banned or deleted accounts also have their volume removed, and the next eligible account is started with a fresh volume and device registration. If fewer accounts are eligible than the configured size, the pool starts as many as it can.
- The pool only manages containers carrying the `capy2api.device-pool=true` label and never deletes manually created external device containers such as `capy-device-test` or `capy-client-direct`.
- Container environment variables include `CAPY_EMAIL` and `CAPY_PASSWORD`, visible through `docker inspect` to anyone with Docker access. Docker Socket access is equivalent to host root; run only on a trusted host and protect the management console.

#### Running Device Containers Manually

If you prefer not to use the automatic device pool, you can still run the repository's device container manually. `Dockerfile.device` is based on Node + Electron/Xvfb, downloads and runs the official Capy Linux client, signs in through CDP, writes device credentials, and keeps the device tunnel online; after the account is synchronized, the gateway routes requests to that online device.

```bash
CAPY_EMAIL=your@mail CAPY_PASSWORD='your-password' docker compose --profile device up -d --build device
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

Open `http://localhost:9487`. On first launch, Capy2Api creates `config.json` with a random `encryption_key` and an empty administrator password. The first visit to the console asks you to set an administrator password of at least 6 characters, signs you in automatically, and stores only a bcrypt hash in the config file. Plaintext passwords entered through settings or a configuration reload are automatically replaced with bcrypt hashes; legacy bcrypt hashes of the old default password `capy2api` are cleared on startup so you must set a new password.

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

### One-click deployment (Docker Hub image)

Published images: `thanatosxingyu/capy2api:latest` (gateway) and `thanatosxingyu/capy2api-device:latest` (device container). The command below pulls both images, tags the device image with the default name, and starts the gateway container:

```bash
docker pull thanatosxingyu/capy2api:latest && \
docker pull thanatosxingyu/capy2api-device:latest && \
docker tag thanatosxingyu/capy2api-device:latest capy2api-device:latest && \
docker run -d \
  --name capy2api \
  --restart unless-stopped \
  --pull always \
  -p 9487:9487 \
  -v "$(pwd)/data:/data" \
  -v /var/run/docker.sock:/var/run/docker.sock \
  -e CAPY2API_CONFIG=/data/config.json \
  -e TZ=Asia/Shanghai \
  thanatosxingyu/capy2api:latest
```

Windows PowerShell:

```powershell
docker pull thanatosxingyu/capy2api:latest
docker pull thanatosxingyu/capy2api-device:latest
docker tag thanatosxingyu/capy2api-device:latest capy2api-device:latest
docker run -d `
  --name capy2api `
  --restart unless-stopped `
  --pull always `
  -p 9487:9487 `
  -v "${PWD}/data:/data" `
  -v /var/run/docker.sock:/var/run/docker.sock `
  -e CAPY2API_CONFIG=/data/config.json `
  -e TZ=Asia/Shanghai `
  thanatosxingyu/capy2api:latest
```

Open `http://localhost:9487` after the container starts and set the management password on the first console visit. Data is stored in the local `data/` directory. The command mounts `/var/run/docker.sock` by default so the automatic device pool can start 3 device containers; if you do not want the pool, remove the mount and disable it in Settings. The automatic device pool uses `capy2api-device:latest` by default; the command above pulls `thanatosxingyu/capy2api-device:latest` and tags it with that default name. You can also set the device container image to `thanatosxingyu/capy2api-device:latest` under Settings → Automatic device pool.

### Local Compose build

The Compose configuration builds images locally from this repository by default, so no published image is required.

```bash
docker compose up -d --build
```

Open `http://localhost:9487` after the container starts. Data is stored in the local `data/` directory. Set the management password on the first console visit. Compose mounts the Docker Socket into the gateway by default so the automatic device pool can start 3 device containers; if you do not want the pool, disable it in Settings or remove the `/var/run/docker.sock` mount from `docker-compose.yml` and set `device_pool_enabled` to `false`.

Build images with custom Docker Hub names:

```bash
docker build -t <dockerhub-user>/capy2api:latest .
docker build -f Dockerfile.device -t <dockerhub-user>/capy2api-device:latest .
```

You can also set `CAPY2API_IMAGE` and `CAPY2API_DEVICE_IMAGE` to choose the image names used by `docker compose`. Start the device service with `--profile device`:

```bash
CAPY_EMAIL=your@mail CAPY_PASSWORD='your-password' docker compose --profile device up -d --build
```

The automatic registration button in the console is a placeholder and does not start registrations; use **Bulk import** to add accounts. To call the retained backend automatic registration API, start the dedicated Chrome debugging bridge on the host separately:

```powershell
powershell -ExecutionPolicy Bypass -File scripts/start-gateway-browser.ps1
```

## Usage

1. Open the console for the first time and set the management password to sign in.
2. Open **Accounts**. In a browser signed in to `https://capy.ai/new`, open DevTools → Application → Cookies → `https://capy.ai`, copy the full value of the `__client` cookie, click **Import login state**, and paste it. A session ID is optional; Capy2Api selects the active session automatically.
3. Alternatively, click **Bulk import** and paste or upload mailbox/password pairs to sign in through Clerk and synchronize accounts. Login passwords are stored encrypted so the automatic device pool can start up to 3 device containers. Task logs stay collapsed until expanded; open details or download JSON/CSV when needed.
4. Check the account status column (**Normal / Banned**, etc.) and click **Refresh all** to synchronize accounts. To clean up banned accounts, click **Delete banned accounts**. The automatic device pool removes a banned account's container and switches to the next eligible account; you can also refresh pool status or run a device container manually.
5. To move an account to another device, export the v2 credential JSON from Accounts and import it on the target device; the account is matched by user ID and synchronized again.
6. Open **API Keys** to see the base URLs/endpoints for each protocol and create an API key for external clients. New keys preselect the currently enabled free models, and the plaintext secret can be copied again from the key list at any time (keys created before this upgrade must be recreated to be copyable).
7. Set the client's base URL to `http://localhost:9487/v1` and use the newly created `sk-capy2-*` API key, or choose the appropriate `/v1/chat/completions`, `/v1/responses`, or `/v1/models` endpoint shown in the UI.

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
| `data_path` | `data/capy2api.db` | SQLite database containing accounts, encrypted login passwords, API key digests and encrypted secrets, settings, counters, and audit records |
| `admin_password` | Empty | Management console password; empty by default and set on the first console visit. Only a bcrypt hash is stored. Legacy hashes of the old default `capy2api` password are cleared on startup |
| `encryption_key` | Randomly generated on first launch | Encryption key for Capy login state, account login passwords, and API key plaintext; do not change or disclose it |
| `device_pool_enabled` | `true` | Enables the automatic device pool; requires the gateway container to mount the Docker Socket |
| `device_pool_size` | `3` | Target number of pooled containers, from 1 to 20; fewer containers start when fewer accounts are eligible |
| `device_image` | `capy2api-device:latest` | Device container image used by the automatic device pool |
| `user_agent` | Chrome browser User-Agent | Outbound User-Agent for Clerk and Capy API requests |
| `capy_api_base_url` | `https://api.capy.ai` | Capy web API base URL |
| `clerk_api_base_url` | `https://clerk.capy.ai` | Clerk sign-in service base URL |
| `mail_api_base_url` | `https://mail.qlu.edu.kg` | JesusMail API base URL used to read mailbox verification codes during automatic registration |
| `mail_api_key` | Empty | JesusMail API key; can also be supplied through `JESUSMAIL_API_KEY` or `CAPY2API_MAIL_API_KEY`. The settings API only returns whether it is configured and never echoes the key |
| `browser_path` | Empty | Optional local Chrome/Edge/Chromium executable path for the retained backend registration API; the console button is currently a placeholder |
| `browser_remote_url` | Empty | Optional Chrome DevTools remote debugging URL, for example `http://127.0.0.1:9340`, or `http://host.docker.internal:9338` for a Docker gateway using the host relay; used by the retained backend registration API |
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
- Any public deployment must sit behind an HTTPS reverse proxy; set a strong management password on the first visit.
- Back up `config.json` and `data/` together. Existing Capy login state, account login passwords, and API key plaintext cannot be decrypted if the `encryption_key` is lost.
- `data/account-jobs/*.json` and device container volumes contain plaintext passwords or client login state; `CAPY_PASSWORD` in device container env can be seen via `docker inspect`. Restrict task files, Docker permissions, and volume access, and avoid leaking them through logs or backups.
- `/var/run/docker.sock` mounted for the automatic device pool is equivalent to host root. Do not expose the console publicly and restrict management sessions that can reach Docker.
- Expose the dedicated browser debugging port only on localhost or a trusted network, never directly to the public internet.
- This is not an official Capy project. Before using it, confirm that your request patterns comply with your account plan and the applicable terms of service.

## Verification

```bash
go test -count=1 -cover ./...
go vet ./...
cd frontend && npm run build
```

The test suite covers Capy login validation and synchronization, credential and login-password encryption, API key digests and encrypted secret re-reads, first-visit administrator setup, free model defaults, banned account cleanup, device pool container creation/ban switching/volume cleanup, model routing, non-streaming and streaming Chat Completions and Responses conversion, Capy error mapping, server-side management sessions, and live configuration reloads.
