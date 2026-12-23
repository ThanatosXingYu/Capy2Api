# Capy2Api

简体中文 | [English](./README.en.md)

Capy2Api 将 Capy 网页版账号统一转换为可供外部应用调用的 OpenAI 兼容接口。它支持导入 Capy 浏览器登录态，同步账号所属组织、已配对设备、模型目录、额度与用量，并提供账号、API Key、模型路由和 Token 用量仪表盘。

## 安全警告

> [!WARNING]
> 本项目仅适合在可信网络环境中使用。部署或使用前，请充分评估以下安全风险：

- **默认使用明文 HTTP**：Capy2Api 本身不提供 TLS。客户端与服务之间的提示词、代码、响应和 API Key 均可能以明文传输；默认监听地址 `:9487` 还可能使服务暴露给同一网络中的其他设备。非纯本机使用时，必须配置 HTTPS 反向代理、防火墙和严格的访问范围。
- **默认管理密码不安全**：首次启动的管理密码为 `capy2api`。OpenAI 兼容接口虽要求使用已创建的 API Key，但任何能访问服务且知道默认密码的人都可能进入管理控制台。首次登录后必须立即修改密码，并妥善保管已签发的 API Key。
- **本地数据包含敏感信息**：Capy 的 `__client` cookie 与 session ID 使用 AES-256-GCM 加密保存，API Key 仅保存 SHA-256 摘要，管理密码仅保存 bcrypt 哈希；但 `config.json` 仍包含 `encryption_key`。同时取得 `config.json` 和 `data/` 的进程或用户可以解密已保存的 Capy 登录态，请严格限制这些文件的读取权限并一同安全备份。
- **审计日志可能保存请求内容**：开启审计调试后，SQLite 数据库会记录请求与响应正文；上游错误响应则始终记录。其中可能包含提示词、源代码、个人信息或其它秘密，请限制数据库访问、控制备份范围，并按数据保留要求及时清理。
- **依赖非官方兼容实现**：本项目调用 Capy 的内部网页版 API 与 Clerk 登录服务，不属于 Capy 官方客户端或受支持集成。上游协议变更可能随时导致服务不可用，使用方式也可能带来账号限制或封禁风险。

**免责声明**：本项目仅供学习和研究，不隶属于 Capy，也未获其官方认可。使用者需自行评估风险、遵守 Capy 的服务条款及适用法律，并对账号封禁、数据泄露、费用或其它损失承担全部责任。

**AI 生成说明**：本项目代码 100% 由 AI 编写，人类仅负责提出需求和审核。

## 已实现

- 手动导入 Capy 登录态：粘贴浏览器登录 `https://capy.ai/new` 后的 `__client` cookie，Capy2Api 会校验 Clerk 会话、解析活跃 session，并加密保存登录态
- 账号同步：读取 Capy 个人资料、首选组织、模型目录、已配对设备、额度余额和用量路由
- 设备执行：自动选择在线配对设备，也可在设置中指定 `capy_device_id` 或开启 `cloud_only`
- OpenAI 兼容端点：`/v1/models`、`/v1/chat/completions`、`/v1/responses`；`/v1/completions` 与 `/v1/embeddings` 返回 `400 unsupported_endpoint`
- 流式代理：以 SSE 实时输出推理与正文，并从 Capy assistant 事件记录输入、输出、缓存和推理 tokens
- 多账号路由：支持按请求随机轮询，或按 API Key + 模型填充固定账号
- 账号凭据迁移：从账号管理导出 v2 凭据包，在另一台设备导入并自动同步账号
- API Key：仅保存 SHA-256 摘要，支持模型白名单、撤销、恢复和过期时间
- 管理安全：bcrypt 密码哈希、HttpOnly + SameSite 会话、登录限速、Capy 登录态 AES-256-GCM 加密落盘
- 仪表盘：请求趋势、请求数、输入/输出 tokens、成功率、延迟、模型分布和最近请求
- 单二进制部署：React 控制台嵌入 Go 服务，另附 Docker/Compose

### Responses API 兼容转换

Capy 网页版 API 基于 Agent，不提供原生 OpenAI Responses 端点。Capy2Api 会把 `/v1/responses` 请求转换为 Chat Completions 语义，构造 Capy prompt，等待 Capy 最终回复，再将普通响应或流式 SSE 转换回 Responses API。响应头 `X-Capy2api-Responses-Compat: chat-completions` 表示本次请求使用了兼容转换。

兼容层支持文本、图片 URL、函数工具、JSON Schema、用量和流式事件。兼容层会接受 `prompt_cache_key`，但不会转发这一缓存路由提示。Chat Completions 无法等价提供的服务端状态（例如 `store=true`、`previous_response_id`）和 OpenAI 内置工具会返回 `400 unsupported_parameter`，不会被静默忽略。

### Capy 执行模型与限制

- 每个 OpenAI 请求都会在选中的设备上创建一个 Capy jam，并轮询 jam 事件流，直到收到 `message_user` 最终回复或错误事件。
- OpenAI `messages` 会被拼接为单条 Capy prompt：system/developer 消息作为系统指令，多轮对话渲染为对话记录。Capy Agent 的工具调用不会以 OpenAI `tool_calls` 形式返回。
- Capy 网页版默认使用收费的云端 Machine。如需在本机执行，请用同一账号登录 Capy 桌面客户端并配对设备，网关会在创建 jam 时携带配对设备的 `deviceId`。没有在线设备时会回退到 Capy 云端，账号没有 credits 时可能返回 `insufficient_quota`。
- Ads 模型（例如 `deepseek/deepseek-v4.1-flash-1214-ads`）在支持地区免费。如果 Capy 返回 `region_unsupported`，请在系统设置中配置 `proxy_url`（或使用环境代理变量），让出站请求从支持地区发出。非 Ads 模型需要 Capy credits。
- 推理档位会从 Chat Completions 的 `reasoning_effort` 或 Responses 的 `reasoning.effort` 映射到模型支持的档位；不支持的值会回退到模型默认档位。

### API Key 路由策略

每个 API Key 可以在“密钥管理”中选择“填充”或“轮询”：

- **填充**：同一 Key 请求同一模型时固定使用同一账号，绑定关系会持久化；账号停用、失效或该模型不可用时才切换。不同 Key 会优先分配到不同账号，账号数量不足时允许共享。
- **轮询**：每次请求从当前可用账号中随机选择，不使用固定绑定。

## 本地运行

要求 Go 1.22+、Node.js 20+。

```bash
cd frontend
npm ci
npm run build
cd ..
go test ./...
go run .
```

打开 `http://localhost:9487`。首次运行会生成 `config.json`、随机 `encryption_key` 和默认管理密码 `capy2api` 的 bcrypt 哈希，登录后应立即在“系统设置”中修改。通过设置页或配置热加载写入的明文密码会自动替换为 bcrypt 哈希。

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

## Docker

Compose 配置会基于当前仓库在本地构建镜像，无需拉取已发布的镜像。

```bash
docker compose up -d --build
```

容器启动后访问 `http://localhost:9487`。数据保存在本地 `data/` 目录。首次启动后访问控制台修改默认密码。

## 使用流程

1. 登录控制台，进入“账号管理”。
2. 在已登录 `https://capy.ai/new` 的浏览器中打开开发者工具 → Application（应用）→ Cookies → `https://capy.ai`，复制名为 `__client` 的 Cookie 完整值；在账号管理点击“导入登录态”并粘贴。Session ID 可选，留空时 Capy2Api 会自动选择活跃会话。
3. 如需在本机执行任务，请用同一账号登录 Capy 桌面客户端并配对设备，然后在账号管理点击“同步”。账号列表会显示组织、在线设备、额度和模型数量。
4. 如需迁移到另一台设备，在账号管理导出 v2 凭据 JSON 文件，并在目标设备导入；导入后会按用户 ID 更新账号并重新同步。
5. 进入“密钥管理”创建外部 API Key；密钥明文只显示一次。
6. 将客户端的 Base URL 设为 `http://localhost:9487/v1`，API Key 使用刚创建的 `sk-capy2-*`。

导出的凭据文件包含 Capy 的 `__client` cookie 与 session ID，只应通过安全渠道传输并像密码一样保管；导入完成后建议立即删除临时文件。

Python SDK 示例：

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

## 配置

| 字段 | 默认值 | 说明 |
|---|---|---|
| `listen_address` | `:9487` | HTTP 监听地址；`PORT` 环境变量优先 |
| `data_path` | `data/capy2api.db` | 保存账号、密钥摘要、设置、计数和审计记录的 SQLite 数据库 |
| `admin_password` | `capy2api` 的 bcrypt 哈希 | 控制台管理密码；明文值会自动哈希并回写 |
| `encryption_key` | 首次启动随机生成 | Capy 登录态加密密钥，不应更换或泄露 |
| `user_agent` | Chrome 浏览器 User-Agent | 访问 Clerk 与 Capy API 时使用的 User-Agent |
| `capy_api_base_url` | `https://api.capy.ai` | Capy 网页版 API 地址 |
| `clerk_api_base_url` | `https://clerk.capy.ai` | Clerk 登录服务地址 |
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

## 安全与运维

- 不要提交 `config.json`、`data/` 或 API Key；这些路径已加入 `.gitignore`。
- 公网部署必须置于 HTTPS 反向代理之后，并修改默认管理密码。
- 备份时必须同时保存 `config.json` 和 `data/`；丢失 `encryption_key` 后现有 Capy 登录态无法解密。
- 本项目非 Capy 官方项目。使用前请确认你的调用方式符合账号套餐和服务条款。

## 验证

```bash
go test -count=1 -cover ./...
go vet ./...
cd frontend && npm run build
```

测试覆盖 Capy 登录态校验与同步、凭据加密、API Key 摘要、模型路由、非流式/流式 Chat Completions 与 Responses 转换、Capy 错误映射、服务端管理会话和配置热加载。
