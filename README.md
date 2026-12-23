# Capy2Api

简体中文 | [English](./README.en.md)

Capy2Api 是一个自托管的 OpenAI 兼容网关，把 Capy 网页版账号统一转换为可供外部应用调用的 API。它复用 Capy 网页版登录态，自动同步账号所属组织、已配对设备、模型目录、额度与用量，并提供账号管理、API Key、模型路由、自动设备池和 Token 用量仪表盘。

> [!WARNING]
> 本项目仅适合在可信网络环境中使用。默认使用明文 HTTP，自动设备池需要挂载 Docker Socket；公网部署必须配置 HTTPS 反向代理和访问控制。完整风险说明见文末「安全与运维」。

**免责声明**：本项目仅供学习和研究，不隶属于 Capy，也未获其官方认可。使用者需自行评估风险、遵守 Capy 的服务条款及适用法律，并对账号封禁、数据泄露、费用或其它损失承担全部责任。

**AI 生成说明**：本项目代码 100% 由 AI 编写，人类仅负责提出需求和审核。

## 快速开始

### 一键 Docker 部署

已发布镜像：

- 网关：`thanatosxingyu/capy2api:latest`
- 设备容器：`thanatosxingyu/capy2api-device:latest`

Linux / macOS：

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

Windows PowerShell：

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

启动后打开 `http://localhost:9487`，首次访问控制台时设置管理密码。数据保存在当前目录的 `data/` 目录。

- 默认挂载 `/var/run/docker.sock` 供自动设备池创建 3 个设备容器；不需要自动设备池时，删除该挂载并在控制台「系统设置 → 自动设备池」关闭开关。
- 自动设备池默认使用 `capy2api-device:latest`，上面的命令已拉取 `thanatosxingyu/capy2api-device:latest` 并打上该标签；也可以在「系统设置 → 自动设备池」直接填写 `thanatosxingyu/capy2api-device:latest`。
- 如果 9487 端口已被占用，修改 `-p` 左侧的宿主机端口，例如 `-p 19487:9487`。

### 更新与重新部署

数据保存在 `data/` 目录；Docker 部署时 `config.json` 也位于 `data/config.json`。更新镜像时先拉取最新镜像，再删除旧容器并用相同参数重新创建，数据不会丢失：

```bash
docker pull thanatosxingyu/capy2api:latest && \
docker pull thanatosxingyu/capy2api-device:latest && \
docker tag thanatosxingyu/capy2api-device:latest capy2api-device:latest && \
docker rm -f capy2api && \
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

如果修改过端口、数据目录或挂载参数，请保留你自己的参数。Windows PowerShell 按同样顺序执行 `docker pull`、`docker tag`、`docker rm -f capy2api`，再重新执行上面的 `docker run` 命令。

设备镜像更新后，删除旧的 `capy2api-device-*` 容器，自动设备池会用新镜像重新创建；也可以等待账号切换或手动触发设备池校准。

常用运维命令：

```bash
docker logs -f capy2api      # 查看日志
docker restart capy2api      # 重启
docker stop capy2api         # 停止
docker rm -f capy2api        # 删除容器（不会删除 data/）
```

### 使用 Docker Compose 本地构建

Compose 配置默认基于当前仓库在本地构建镜像：

```bash
docker compose up -d --build
```

容器启动后访问 `http://localhost:9487`，数据保存在本地 `data/` 目录。Compose 默认为网关挂载 Docker Socket，以便自动设备池启动 3 个设备容器；如不需要自动设备池，可在设置中关闭，或移除 `docker-compose.yml` 中的 `/var/run/docker.sock` 挂载并设置 `device_pool_enabled` 为 `false`。

构建带自定义 Docker Hub 名称的镜像：

```bash
docker build -t <dockerhub-user>/capy2api:latest .
docker build -f Dockerfile.device -t <dockerhub-user>/capy2api-device:latest .
```

也可以分别通过 `CAPY2API_IMAGE` 和 `CAPY2API_DEVICE_IMAGE` 指定 `docker compose` 使用的镜像名。设备服务使用 `--profile device` 启动：

```bash
CAPY_EMAIL=your@mail CAPY_PASSWORD='your-password' docker compose --profile device up -d --build
```

### 本地运行

要求 Go 1.22+、Node.js 20+。

```bash
cd frontend
npm ci
npm run build
cd ..
go test ./...
go run .
```

打开 `http://localhost:9487`。首次运行会生成 `config.json` 和随机 `encryption_key`，管理密码默认为空；首次访问控制台时会要求设置一个至少 6 位的管理密码，设置后自动登录，配置文件中仅保存 bcrypt 哈希。通过设置页或配置热加载写入的明文密码会自动替换为 bcrypt 哈希；旧版本遗留的默认密码 `capy2api` 会在升级启动时清除并要求重新设置。

也可以先使用示例配置：

```bash
cp config.example.json config.json
go run .
```

Windows PowerShell 对应命令：

```powershell
Copy-Item config.example.json config.json
go run .
```

### 首次使用

1. 打开 `http://localhost:9487`，首次访问时设置管理密码并登录。
2. 进入「账号管理」，通过「导入登录态」或「批量导入」添加 Capy 账号。
3. 进入「密钥管理」，创建 API Key，并确认已启用需要的模型。
4. 将客户端的 Base URL 设为 `http://localhost:9487/v1`，API Key 使用刚创建的 `sk-capy2-*`。

## 功能特性

- **账号接入**：支持手动导入 `__client` 登录态、批量导入邮箱密码、后台账号任务、账号状态识别（正常/已暂停/异常/已封禁）、一键刷新与批量删除被封账号；账号登录密码使用 AES-256-GCM 加密保存。
- **账号同步**：读取 Capy 个人资料、首选组织、模型目录、已配对设备、额度余额和用量路由。
- **自动设备池**：默认启用，最多启动 3 个设备容器（可在设置中调整）；为已保存登录密码的可用账号自动上线设备，账号被封禁或不可用时自动销毁容器并切换到下一个可用账号；支持 `capy_device_id`、`cloud_only` 和手动设备容器。
- **OpenAI 兼容接口**：提供 `/v1/models`、`/v1/chat/completions`、`/v1/responses`；`/v1/completions` 与 `/v1/embeddings` 返回 `400 unsupported_endpoint`。
- **流式与用量**：SSE 实时输出推理与正文，记录输入、输出、缓存和推理 tokens。
- **多账号路由**：支持按请求随机轮询，或按 API Key + 模型填充固定账号。
- **免费模型策略**：自动识别 Ads 或输入/输出价格为 0 的免费模型（如 3 个 Ads 模型和 `particle/particle-1`），默认只启用免费模型并置顶显示为绿色，其余模型默认关闭但仍会列出，可手动启用。
- **密钥管理**：展示 `/v1`、`/v1/chat/completions`、`/v1/responses`、`/v1/models` 等协议地址；新建密钥默认选中当前启用的免费模型；API Key 保留 SHA-256 摘要用于鉴权，支持模型白名单、撤销、恢复、过期时间，以及创建后重复复制密钥明文（AES-256-GCM 加密保存）。
- **账号迁移**：支持从账号管理导出 v2 凭据包，在另一台设备导入并自动同步账号。
- **管理安全**：首次访问设置管理密码、bcrypt 密码哈希、HttpOnly + SameSite 会话、登录限速、Capy 登录态与登录密码 AES-256-GCM 加密落盘。
- **仪表盘**：请求趋势、请求数、输入/输出 tokens、成功率、延迟、模型分布和最近请求。
- **部署**：单二进制部署，React 控制台嵌入 Go 服务；提供 Docker 镜像和 Compose 配置。

## 使用指南

### 账号导入与任务记录

控制台「账号管理」中的「自动注册（占位）」按钮当前仅作界面占位，不会发起注册请求。添加 Capy 账号请使用以下两种方式：

1. **手动导入登录态**：在已登录 `https://capy.ai/new` 的浏览器中复制名为 `__client` 的 Cookie 完整值，在账号管理点击「导入登录态」并粘贴。Session ID 可选，留空时 Capy2Api 会自动选择活跃会话。
2. **批量导入邮箱密码**：在账号管理点击「批量导入」，粘贴或上传文件，支持每行 `邮箱 密码`、`邮箱,密码`、`邮箱----密码` 等格式。后端会通过 Clerk 密码登录并自动同步组织、模型和配对设备。
3. 批量导入成功后，账号登录密码会使用 AES-256-GCM 加密保存到数据库，仅用于自动设备池创建对应设备容器；未保存登录密码的账号不会进入设备池。
4. 账号同步或请求返回 `capy/AccountSuspended` 时，账号状态会标记为「已封禁」；账号页支持「一键刷新」同步所有账号，以及「一键删除被封账号」批量清理封禁账号和对应设备容器/卷。

任务进度和结果持久化在 `data/account-jobs/<job_id>.json`（目录权限 0700、文件 0600）。账号页的任务记录默认收起为紧凑列表，可点击展开、查看详情弹窗（含每个邮箱的明文密码）并下载 JSON 或 CSV。服务重启后仍可查看历史任务；重启时尚未完成的任务会标记为中断失败，需要重新提交。任务文件包含明文密码，请妥善保管。

如需迁移到另一台设备，在账号管理导出 v2 凭据 JSON 文件，并在目标设备导入；导入后会按用户 ID 更新账号并重新同步。导出的凭据文件包含 Capy 的 `__client` cookie 与 session ID，只应通过安全渠道传输并像密码一样保管；导入完成后建议立即删除临时文件。

如需调用保留的后端自动注册接口，可配置 `mail_api_base_url`、`mail_api_key` 和专用 Chrome 调试通道（`browser_path` / `browser_remote_url`），并启动：

```powershell
powershell -ExecutionPolicy Bypass -File scripts/start-gateway-browser.ps1
```

> [!IMPORTANT]
> 实测通过机房/数据中心代理注册或登录 Capy 可能触发账号风控，返回 `capy/AccountSuspended`。建议 Clerk 登录、网关的 Capy API 请求和设备容器使用稳定直连网络；如果只是为了解决 Ads 模型地区限制而配置 `proxy_url`，请确保网关和设备容器使用一致的出口，并自行评估风控风险。使用住宅代理时也应选择固定、干净的出口。

### API Key 路由策略

每个 API Key 可以在「密钥管理」中选择「填充」或「轮询」：

- **填充**：同一 Key 请求同一模型时固定使用同一账号，绑定关系会持久化；账号停用、失效或该模型不可用时才切换。不同 Key 会优先分配到不同账号，账号数量不足时允许共享。
- **轮询**：每次请求从当前可用账号中随机选择，不使用固定绑定。

### 调用示例

Python SDK：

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

流式请求：

```bash
curl http://localhost:9487/v1/chat/completions \
  -H "Authorization: Bearer sk-capy2-your-key" \
  -H "Content-Type: application/json" \
  -d '{"model":"deepseek/deepseek-v4.1-flash-1214-ads","stream":true,"messages":[{"role":"user","content":"hello"}]}'
```

## 技术说明

### Responses API 兼容转换

Capy 网页版 API 基于 Agent，不提供原生 OpenAI Responses 端点。Capy2Api 会把 `/v1/responses` 请求转换为 Chat Completions 语义，构造 Capy prompt，等待 Capy 最终回复，再将普通响应或流式 SSE 转换回 Responses API。响应头 `X-Capy2api-Responses-Compat: chat-completions` 表示本次请求使用了兼容转换。

兼容层支持文本、图片 URL、函数工具、JSON Schema、用量和流式事件。兼容层会接受 `prompt_cache_key`，但不会转发这一缓存路由提示。Chat Completions 无法等价提供的服务端状态（例如 `store=true`、`previous_response_id`）和 OpenAI 内置工具会返回 `400 unsupported_parameter`，不会被静默忽略。

### Capy 执行模型与限制

- 每个 OpenAI 请求都会在选中的设备上创建一个 Capy jam，并轮询 jam 事件流，直到收到 `message_user` 最终回复或错误事件。
- OpenAI `messages` 会被拼接为单条 Capy prompt：system/developer 消息作为系统指令，多轮对话渲染为对话记录。Capy Agent 的工具调用不会以 OpenAI `tool_calls` 形式返回。
- Capy 网页版默认使用收费的云端 Machine。如需在本机执行，可用同一账号登录 Capy 桌面客户端并配对设备，或直接运行下文的设备容器；网关会在创建 jam 时携带配对设备的 `deviceId`。没有在线设备时会回退到 Capy 云端，账号没有 credits 时可能返回 `insufficient_quota`。
- Ads 模型（例如 `deepseek/deepseek-v4.1-flash-1214-ads`）在支持地区免费。如果 Capy 返回 `region_unsupported`，请在系统设置中配置 `proxy_url`（或使用环境代理变量），让出站请求从支持地区发出。非 Ads 模型需要 Capy credits。注意：代理只应用于网关的 Capy API 出站请求；自动注册和账号登录建议使用稳定的直连网络，详见上方风控提示。
- 推理档位会从 Chat Completions 的 `reasoning_effort` 或 Responses 的 `reasoning.effort` 映射到模型支持的档位；不支持的值会回退到模型默认档位。

### 自动设备池与设备容器

自动设备池默认启用，目标数量默认为 3，使用镜像 `capy2api-device:latest`。网关通过挂载的 Docker Socket 自动创建、启动、清理设备容器；`docker-compose.yml` 已默认为网关挂载 `/var/run/docker.sock`。如果部署环境不允许挂载 Docker Socket，请在「系统设置 → 自动设备池」关闭开关。

- 进入自动设备池的账号必须同时满足：已启用、状态为「正常」、存在邮箱和组织 ID，并且已保存可解密的登录密码（通过批量导入写入）。
- 设备池每 10 秒自动校准一次，也可在账号页点击「刷新设备池」立即校准；为每个入选账号创建容器 `capy2api-device-<accountID>` 和数据卷 `capy2api-device-<accountID>-home`，并添加 `capy2api.device-pool=true`、`capy2api.account-id=<accountID>` 标签。
- 优先保留已在线的可用容器，其余名额优先分配给当前没有在线设备的账号；容器启动后会自动调用账号同步，待新设备完成注册并显示在线后用于执行任务。
- 当账号被封禁、删除、停用或移除登录密码时，设备池会自动移除对应容器；封禁或删除账号还会清理其数据卷，并自动选择下一个可用账号创建新容器和重新注册设备。没有足够可用账号时，设备池会按实际可用账号数启动。
- 设备池只管理带有 `capy2api.device-pool=true` 标签的容器，不会删除手动创建的外部设备容器（如 `capy-device-test`、`capy-client-direct`）。
- 容器环境变量包含 `CAPY_EMAIL`、`CAPY_PASSWORD`，拥有宿主机 Docker 权限的用户可以通过 `docker inspect` 查看。Docker Socket 等同于宿主机高权限，请只在可信本机运行并保护管理控制台。

#### 手动运行设备容器

如果不想使用自动设备池，也可以手动运行仓库提供的设备容器。`Dockerfile.device` 基于 Node + Electron/Xvfb，下载并运行官方 Capy Linux 客户端，通过 CDP 自动登录、写入设备凭据并保持设备通道在线；账号同步后，网关会把任务路由到该在线设备。

```bash
CAPY_EMAIL=your@mail CAPY_PASSWORD='your-password' docker compose --profile device up -d --build device
```

Windows PowerShell：

```powershell
$env:CAPY_EMAIL="your@mail"; $env:CAPY_PASSWORD="your-password"; docker compose --profile device up -d --build device
```

- 设备登录态保存在 `capy-device-home` 卷（容器内 `/home/capy`），重启无需重新登录；更换账号时删除该卷后重建。
- 需要代理时设置 `CAPY_PROXY`（同时用于客户端启动参数）。
- 设备容器必须能访问 Capy API 与设备通道；如果网关设置了 `cloud_only=true`，请求会忽略设备并使用云端 Machine。
- 启动后在控制台确认该账号设备显示在线，再发送 OpenAI 请求。
- 单独构建设备镜像：`docker build -f Dockerfile.device -t <dockerhub-user>/capy2api-device:latest .`

### 配置

| 字段 | 默认值 | 说明 |
|---|---|---|
| `listen_address` | `:9487` | HTTP 监听地址；`PORT` 环境变量优先 |
| `data_path` | `data/capy2api.db` | 保存账号、加密登录密码、API Key 摘要与密文、设置、计数和审计记录的 SQLite 数据库 |
| `admin_password` | 空 | 控制台管理密码；默认为空，首次访问时在控制台设置，配置文件中仅保存 bcrypt 哈希。旧默认密码 `capy2api` 的哈希会在升级启动时自动清除 |
| `encryption_key` | 首次启动随机生成 | 加密 Capy 登录态、账号登录密码和 API Key 明文的密钥，不应更换或泄露 |
| `device_pool_enabled` | `true` | 是否启用自动设备池；需要网关容器挂载 Docker Socket |
| `device_pool_size` | `3` | 自动设备池目标容器数量，范围 1-20；可用账号不足时按实际数量启动 |
| `device_image` | `capy2api-device:latest` | 自动设备池创建的设备容器镜像 |
| `user_agent` | Chrome 浏览器 User-Agent | 访问 Clerk 与 Capy API 时使用的 User-Agent |
| `capy_api_base_url` | `https://api.capy.ai` | Capy 网页版 API 地址 |
| `clerk_api_base_url` | `https://clerk.capy.ai` | Clerk 登录服务地址 |
| `mail_api_base_url` | `https://mail.qlu.edu.kg` | JesusMail API 地址，用于自动注册时读取邮箱验证码 |
| `mail_api_key` | 空 | JesusMail API Key；也可通过 `JESUSMAIL_API_KEY` 或 `CAPY2API_MAIL_API_KEY` 环境变量提供。设置接口只返回是否已配置，不回传明文 |
| `browser_path` | 空 | 可选本机 Chrome/Edge/Chromium 可执行文件路径；用于保留的后端自动注册接口，控制台按钮目前为占位 |
| `browser_remote_url` | 空 | 可选 Chrome DevTools 远程调试地址，例如 `http://127.0.0.1:9340`，Docker 网关访问宿主机转发时为 `http://host.docker.internal:9338`；用于保留的后端自动注册接口 |
| `capy_client_id` | 首次启动随机生成 | `x-capy-client-id` 请求头，16-64 位 |
| `capy_client_surface` | `web` | `x-capy-client-surface` 请求头 |
| `capy_client_features` | `message-edit,visual,ads-models,needs-you,tolerant-models` | `x-capy-client-features` 请求头 |
| `capy_timezone` | `Asia/Shanghai` | `x-capy-timezone` 请求头 |
| `proxy_url` | 空 | 可选出站代理地址，例如 `http://127.0.0.1:7897`；为空时使用环境代理变量 |
| `cloud_only` | `false` | 开启后请求不携带配对设备，直接使用 Capy 云端 Machine |
| `capy_device_id` | 空 | 可选设备 ID 覆盖；为空时自动选择第一个在线设备 |
| `audit_debug_enabled` | `false` | 开启后记录完整请求/响应正文及脱敏 Header |
| `audit_retention_days` | `30` | 手动清理完整请求审计记录时默认使用的保留天数 |
| `audit_detail_retention_days` | `30` | 手动清理请求/响应正文、Header、错误和重试详情时默认使用的保留天数 |
| `request_timeout_seconds` | `120` | Capy jam 等待超时范围 5-600 秒 |

所有运行状态均写入 `data_path` 指向的 SQLite 数据库，包括账号、API Key、模型设置，以及用于仪表盘聚合的最近 50,000 条请求记录。默认只记录请求元数据与用量；开启审计调试模式后才保存请求/响应正文和 Header。无论调试模式是否开启，上游返回非 200 状态时都会保存其响应正文和 Header。认证、Cookie、Token、API Key 及签名 Header 的值会被脱敏。

设置环境变量 `CAPY2API_REPOSITORY_URL` 为 GitHub 仓库地址（例如 `https://github.com/<owner>/<repo>`）可启用版本更新检查；未设置时跳过更新检查。

### 安全与运维

> [!WARNING]
> 本项目仅适合在可信网络环境中使用。部署或使用前，请充分评估以下安全风险：

- **默认使用明文 HTTP**：Capy2Api 本身不提供 TLS。客户端与服务之间的提示词、代码、响应和 API Key 均可能以明文传输；默认监听地址 `:9487` 还可能使服务暴露给同一网络中的其他设备。非纯本机使用时，必须配置 HTTPS 反向代理、防火墙和严格的访问范围。
- **首次访问需设置管理密码**：系统默认不配置管理密码，首次打开控制台时必须先设置一个至少 6 位的管理密码，随后才能进入控制台。OpenAI 兼容接口仍要求使用已创建的 API Key；请妥善保管管理密码、API Key 和 Docker Socket 权限。
- **Docker Socket 等同于宿主机高权限**：自动设备池需要把 `/var/run/docker.sock` 挂载到网关容器，以便创建和销毁设备容器。获得网关容器或管理控制台的攻击者可以借此控制宿主机 Docker，请勿将网关直接暴露到公网，并限制管理会话访问。
- **本地数据包含敏感信息**：Capy 的 `__client` cookie、session ID、账号登录密码和用于控制台重复复制的 API Key 均使用 AES-256-GCM 加密保存，同时保留 API Key 的 SHA-256 摘要用于鉴权，管理密码仅保存 bcrypt 哈希；但 `config.json` 仍包含 `encryption_key`。同时取得 `config.json` 和 `data/` 的进程或用户可以解密已保存的 Capy 登录态、登录密码和 API Key 明文，请严格限制这些文件的读取权限并一同安全备份。
- **审计日志可能保存请求内容**：开启审计调试后，SQLite 数据库会记录请求与响应正文；上游错误响应则始终记录。其中可能包含提示词、源代码、个人信息或其它秘密，请限制数据库访问、控制备份范围，并按数据保留要求及时清理。
- **账号任务和设备容器会保存明文密码**：批量导入任务的结果文件 `data/account-jobs/<job_id>.json` 会在管理员主动查看详情或下载时提供每个邮箱的明文密码，便于迁移和保管；自动设备池创建容器时会把 `CAPY_EMAIL`、`CAPY_PASSWORD` 作为环境变量传入，拥有宿主机 Docker 权限的人可通过 `docker inspect` 看到。请限制任务文件、Docker 权限和容器卷的访问，不要提交到版本库或通过不安全渠道分享。
- **依赖非官方兼容实现**：本项目调用 Capy 的内部网页版 API 与 Clerk 登录服务，不属于 Capy 官方客户端或受支持集成。上游协议变更可能随时导致服务不可用，使用方式也可能带来账号限制或封禁风险。

- 不要提交 `config.json`、`data/` 或 API Key；这些路径已加入 `.gitignore`。
- 公网部署必须置于 HTTPS 反向代理之后；首次访问时立即设置强管理密码。
- 备份时必须同时保存 `config.json` 和 `data/`；丢失 `encryption_key` 后现有 Capy 登录态、账号登录密码和 API Key 明文无法解密。
- `data/account-jobs/*.json` 和设备容器卷包含明文密码或客户端登录态；设备容器环境变量中的 `CAPY_PASSWORD` 可通过 `docker inspect` 查看，请限制任务文件、Docker 权限和卷访问并避免随日志、备份泄露。
- 自动设备池挂载的 `/var/run/docker.sock` 等同于宿主机高权限；请勿把控制台暴露到公网，并限制可访问 Docker 的管理会话。
- 专用浏览器调试端口只应监听本机或可信网络，不要直接暴露到公网。
- 本项目非 Capy 官方项目。使用前请确认你的调用方式符合账号套餐和服务条款。

### 验证

```bash
go test -count=1 -cover ./...
go vet ./...
cd frontend && npm run build
```

测试覆盖 Capy 登录态校验与同步、凭据与登录密码加密、API Key 摘要与重复读取密文、首次访问设置管理密码、模型默认免费策略、已封禁账号删除、自动设备池容器创建/封禁切换/卷清理、模型路由、非流式/流式 Chat Completions 与 Responses 转换、Capy 错误映射、服务端管理会话和配置热加载。
