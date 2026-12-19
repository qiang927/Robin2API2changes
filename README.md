# Robin2API

`Robin2API` 是一款使用 Go 1.24+ 纯标准库构建的轻量多协议 AI 网关，面向 Google Gemini 账号池提供多账号轮询调度、配额实时探测、多轮对话省流缓存、三级自动出站代理，以及内嵌式单页 Web 管理台（`go:embed` 单文件打包，零外部运行时依赖）。

> **⚠️ 重要合规提示**：本项目仅限个人学习与技术研究使用，严禁用于任何商业售卖、API 转售、有偿代搭、代充代刷、公开/收费共享池或任何违反上游平台服务条款与法律法规的用途。下载、编译或使用本项目即表示您已阅读并同意文末[免责声明](#免责声明)。

- **作者**：`VILK`
- **版本**：`v1.4.0`
- **许可证**：[MIT License](LICENSE)（Copyright © 2026 VILK）
- **技术栈**：Go 1.24+ 纯标准库（零第三方运行时依赖，不启用 CGO，单页控制台使用 `go:embed` 内嵌）

---

## 核心特性

- **多协议 AI 网关**
  - `GET /v1/models`：按账号池当前实际启用且具备资格的账号动态生成可用模型目录（无有效账号时返回空列表），支持自定义模型别名与单模型启停规则。
  - `POST /v1/chat/completions`：兼容 OpenAI Chat Completions 协议（流式 SSE、非流式响应、函数工具调用、结构化 JSON 输出与多模态图片输入）。
  - `POST /v1/responses`：兼容 OpenAI Responses API 双向转换（含推理强度配置与流式事件）。
  - `POST /v1/messages`：兼容 Anthropic Messages API 双向转换（含思考模式、Tool Use / Tool Result 与流式 SSE），可直接对接 Claude Code 等客户端。
  - `POST /mcp`：提供 MCP JSON-RPC 2.0 工具接口。
- **流式 / 非流式可控**
  - 客户端用请求体 `stream` 字段选择 SSE 或完整 JSON；管理台「系统设置」可切换「跟随客户端 / 始终流式 / 始终非流式」，强制模式对三种协议同时生效。
- **多账号调度与高可用**
  - 支持 Google OAuth PKCE 手动粘贴回调授权、服务条款确认、并发单飞自动续期及订阅等级与配额实时探测。
  - 支持多账号轮询、会话粘性绑定、模型感知并发排队控制、限流自动重试、空响应单次自动重试以及多轮对话省流缓存。
  - 支持 `vk-` 独立 API 密钥鉴权与管理台密码隔离。
- **三级动态出站代理**
  - 当网页「系统设置」出站代理留空时，按优先级自动选择：**手动代理 > 系统环境变量（`HTTPS_PROXY` / `HTTP_PROXY` / `ALL_PROXY`）> Windows 系统代理自动跟随 > 直连**。
  - 实时响应本地代理开关与端口切换，无需重启服务；在无系统代理的 Linux / macOS 服务器环境下自动直连。
- **内嵌单页 Web 管理台**
  - 提供「暗夜赛博（默认）」「暖纸浅色」「奶油复古」三套主题一键切换（`localStorage` 持久化），覆盖「系统概览」「账号管理」「模型列表」「API 密钥」「运行日志」「系统设置」六大模块。
  - 支持一键并发刷新全部账号额度、查看周额度明细弹窗、四级内存日志实时检索与代理连通性测速。
- **容器部署与可选 Cloudflare KV 持久化**
  - 提供多阶段构建的 `Dockerfile`、`docker-compose.yml` 与 Render `render.yaml`：非 root 运行、`/data` 数据卷、内置 `/healthz` 健康检查。
  - 可选 Cloudflare KV 作为持久化后端，适配无状态容器平台（Render 免费实例、Cloud Run、Fly Machines 等）；本地 `state.json` 作为写穿镜像，KV 为空时自动迁移，读取失败时自动降级为仅本地写入。

---

## 模型与思考档位

对外模型按「基础模型 × 思考档位」展开，`GET /v1/models` 会结合账号池订阅等级动态过滤：

| 模型 ID | 定位 | 默认订阅可用性 |
| --- | --- | --- |
| `gemini-auto` | 自动路由 | 全部 |
| `gemini-helium-low/medium/high` | 快速高效（接替 Hydrogen） | 全部 |
| `gemini-neon-low/medium/high` | 主力均衡 | Plus / Pro / Ultra（Free 默认不路由，实测验证后可放行） |
| `gemini-carbon-low/medium/high` | 深度推理 | Ultra / Ultra Pro（Free/Plus 实测验证后可放行；**Pro 不包含 Carbon**） |

- 思考档位 `low` / `medium` / `high` 分别对应上游 `0` / `1` / `2`；后缀只作为默认值，请求里显式传入 `thinking_level`、`reasoning_effort` 或 Anthropic `thinking` 时以显式值为准。
- Helium 与已退役的 Hydrogen 共用 Robin FAST 模式（上游字段 47 的值 `1`），因此 Hydrogen 请求会自动路由到 Helium。普通对话必须省略 TemporaryChat 字段 31，否则上游会强锁为模式 `6`（Flash-Lite + thinking=1）并触发模型漂移校验；一次性会话由网关在回合结束后异步清理。
- 典型账号池：Ultra 看到 10 个模型；Pro 看到 7 个（无 Carbon）；Free 看到 4 个（Auto + Helium 三档）。
- 兼容入口：`gemini-helium` 默认使用 `high`；旧 ID `gemini-hydrogen` 及 `gemini-hydrogen-low/medium/high` 仍保留相同思考档，解析后归一到对应的 Helium 模型并路由到同一上游模式。`gemini-neon`、`gemini-flash-lite`、`gemini-carbon` 也仍可请求，但这些兼容名称不再出现在模型列表中。
- 模型别名、单模型启停仍可在管理台配置；禁用旧基础 ID（如 `gemini-neon`）会同时禁用其全部档位变体。

### 流式 / 非流式响应

管理台「系统设置 → 流式 / 非流式响应」提供三种模式：

- **跟随客户端（默认）**：请求 `"stream": true` 返回 SSE，其余返回完整 JSON。
- **始终流式（SSE）**：即使客户端没传 `stream`，也按对应协议的 SSE 事件返回。
- **始终非流式（JSON）**：即使请求了 `stream: true`，也聚合成完整 JSON 返回。

强制模式会覆盖客户端选择，适用于统一接入或规避中间层缓冲；但强制流式时，不会解析 SSE 的客户端可能报错，强制非流式时请求流式的 SDK 会收到一整段 JSON。修改后立即生效，无需重启。

自定义 API 密钥：管理台「API 密钥」页签发时可在可选输入框填入 `vk-` 开头的自定义值（8–128 位，字母/数字/`.`/`_`/`-`），留空则随机生成；状态快照中同时保存密钥哈希与一份明文（供管理台再次复制），请像保护管理员密码一样保护数据目录与 KV。

---

## 快速启动

### 方式一：使用预编译发布包

解压对应平台压缩包后直接运行：

- **Windows**：双击 `start.bat`（自动编译或启动）或直接运行 `robin2api.exe`
- **Linux / macOS**：执行 `chmod +x robin2api && ./robin2api`

默认监听 `http://127.0.0.1:8787`，首次打开网页管理台按引导设置管理员密码后即可使用。

### 方式二：源码编译（Go 1.24+）

```bash
# 运行静态检查与全部单元测试
go vet ./...
go test ./...

# 跨平台无 CGO 干净编译（剥离本机路径与调试符号）
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o robin2api.exe ./cmd/robin2api
GOOS=linux   GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o robin2api ./cmd/robin2api
GOOS=linux   GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o robin2api ./cmd/robin2api
GOOS=darwin  GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o robin2api ./cmd/robin2api
```

### 方式三：Docker / Docker Compose

```bash
# 直接构建并运行（数据保存在命名卷 robin-data 中）
docker build -t robin2api:1.4.0 .
docker run -d --name robin2api \
  -p 8787:8787 \
  -v robin-data:/data \
  -e ROBIN_ADMIN_PASSWORD=请替换为强密码 \
  robin2api:1.4.0

# 或者用 Compose（复制环境变量模板后按需修改）
cp .env.example .env
docker compose up -d --build
```

- 镜像内固定 `ROBIN_HOST=0.0.0.0`，数据目录为 `/data`，以 UID `10001` 的非 root 用户运行。
- 健康检查探测 `http://127.0.0.1:<端口>/healthz`；升级时执行 `docker compose build --pull && docker compose up -d`，命名卷会保留状态。
- 容器默认读取 `ROBIN_PORT`，其次读取 PaaS 平台注入的 `PORT`（Render / Cloud Run 等），都未设置时使用 `8787`。
- 仓库自带 `render.yaml`：在 Render 选择 **New → Blueprint** 指向本仓库即可；Render 免费实例的磁盘是临时的，请务必按下文启用 Cloudflare KV。

### 常用环境变量

| 变量名 | 默认值 | 说明 |
| --- | --- | --- |
| `ROBIN_HOST` | `127.0.0.1` | 监听地址（容器内为 `0.0.0.0`） |
| `ROBIN_PORT` | `8787` | 监听端口 |
| `PORT` | 空 | PaaS 平台注入的端口，优先级低于 `ROBIN_PORT` |
| `ROBIN_DATA_DIR` | `./data` | 配置与账号状态持久化目录（容器内为 `/data`） |
| `ROBIN_ADMIN_PASSWORD` | 空（首次网页设置） | 可选预设管理台登录密码 |
| `ROBIN_OAUTH_CLIENT_ID` | 内置默认值（可选环境变量或 `config.json` 覆盖） | 可选自定义 Google OAuth Client ID |
| `ROBIN_OAUTH_CLIENT_SECRET` | 内置默认值（可选环境变量或 `config.json` 覆盖） | 可选自定义 Google OAuth Client Secret |
| `CF_ACCOUNT_ID` | 空 | Cloudflare 账号 ID（与下面两项同时提供才启用 KV） |
| `CF_KV_NAMESPACE_ID` | 空 | Cloudflare KV Namespace ID |
| `CF_KV_API_TOKEN` | 空 | Cloudflare API Token，需 `Account → Workers KV Storage → Edit` 权限 |
| `CF_KV_KEY` | `robin2api/state.json` | KV 中的状态键名 |
| `CF_KV_DEBOUNCE_MS` | `60000` | KV 快照合并写入间隔（毫秒，范围 1000–600000） |
| `HTTPS_PROXY` / `HTTP_PROXY` / `ALL_PROXY` | 空 | 可选环境变量代理（优先级低于网页手动代理） |

### Cloudflare KV 持久化（可选）

适用于数据盘会在重启/重新部署后丢失的平台，或希望把账号池与密钥集中保存在 Cloudflare 上的场景。未设置三项 `CF_*` 变量时，网关完全使用本地文件，行为与旧版本一致。

1. 创建 KV Namespace（任选其一）：
   ```bash
   npx wrangler kv namespace create robin2api
   ```
   或在 Cloudflare Dashboard → **Workers & Pages → KV → Create namespace**，记下 Namespace ID。
2. 创建 API Token：**My Profile → API Tokens → Create Token**，权限选择 `Account → Workers KV Storage → Edit`，并限定到目标账号；记下 Token 与 Account ID。
3. 配置环境变量（Docker Compose 可写入 `.env`）：
   ```bash
   CF_ACCOUNT_ID=你的账号ID
   CF_KV_NAMESPACE_ID=你的NamespaceID
   CF_KV_API_TOKEN=你的APIToken
   CF_KV_KEY=robin2api/state.json        # 可选
   CF_KV_DEBOUNCE_MS=60000               # 可选
   ```
4. 重启服务。管理台「系统概览 → 运行指标 → 状态存储」会显示当前存储模式与最近同步时间。

工作方式与注意事项：

- **启动以 KV 为准**：KV 中已有状态时覆盖本地 `state.json`；KV 为空时把本地状态迁移上去，因此对已有部署开启 KV 不会丢账号。
- **失败安全**：如果启动时读取 KV 失败或内容无法解析，网关保留本地状态并停用远端写入（管理台显示「KV 已降级」），不会用空状态覆盖 KV。
- **写入合并**：每次变更先原子写本地文件，再按 `CF_KV_DEBOUNCE_MS` 合并为整份快照写入 KV；正常退出（SIGTERM / Ctrl+C）会立即补写最后一次快照。
- **免费额度**：Cloudflare KV 免费计划约 1000 次写/天。默认 60 秒合并意味着持续有流量时最多约 1440 次/天，实际个人使用通常远低于此；若接近上限可调大 `CF_KV_DEBOUNCE_MS`。
- **单实例写入**：状态以整份快照最后写入者为准，请不要让多个实例共用同一个 `CF_KV_KEY`；离线 `robin2api login` 也会读写 KV，写入后请重启运行中的实例（或优先使用管理台在线添加账号）。
- **敏感数据**：KV 中的快照包含 Google refresh token、`vk-` API 密钥明文（管理台复制用）与管理员密码哈希，请限制 Namespace 与 Token 的访问权限。Cloudflare 会对静态数据加密，但这不等同于端到端加密。

### 接口调用示例

```bash
# 查询当前账号池可用模型
curl -s http://127.0.0.1:8787/v1/models \
  -H "Authorization: Bearer vk-你的密钥"

# OpenAI Chat Completions
curl -s http://127.0.0.1:8787/v1/chat/completions \
  -H "Authorization: Bearer vk-你的密钥" \
  -H "Content-Type: application/json" \
  -d '{"model":"gemini-neon","messages":[{"role":"user","content":"你好"}]}'

# Anthropic Messages API
curl -s http://127.0.0.1:8787/v1/messages \
  -H "x-api-key: vk-你的密钥" \
  -H "Content-Type: application/json" \
  -d '{"model":"gemini-neon","max_tokens":256,"messages":[{"role":"user","content":"你好"}]}'
```

---

## 免责声明

1. **仅限个人学习与技术研究**：本项目（`Robin2API`）仅用于个人学习、技术交流与协议互操作性研究，严禁将本项目（或其源码、编译产物、衍生服务）用于任何形式的商业售卖、API 转售、有偿代搭、代充代刷、公开或收费算力共享池，以及任何违反法律法规的用途。
2. **无官方关联**：本项目与 Google LLC、OpenAI、Anthropic 或任何其他上游平台均无任何隶属、合作、授权或背书关系。涉及的商标、产品名称及服务权益均归其各自权利人所有。
3. **合规与风险自负**：通过非官方客户端或网关调用接口可能违反上游平台的用户服务协议（ToS），并可能引发账号受限、配额清零、封禁及其他合规风险。使用者必须在遵守当地法律法规及个人自用范围内谨慎使用本项目；因使用、修改或滥用本项目产生的一切直接或间接后果（包括但不限于账号损失、数据损失及法律责任）均由使用者本人自行承担，项目作者不承担任何责任。
4. **条款生效**：任何个人或组织在下载、克隆、编译、部署或使用本项目的任意部分时，即视为已充分阅读、理解并完全同意上述全部条款；如不同意，请立即停止使用并删除本项目全部文件。
