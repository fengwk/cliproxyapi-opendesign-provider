# cliproxyapi-opendesign-provider

CLIProxyAPI（CPA）的 **OpenDesign Cloud** 原生插件。它是一个薄插件：只声明
`auth_provider`、`model_provider`、`quota_provider`、`management_api` 四项能力，
**不注册执行器、不参与调度、不拦截请求、不读取请求体**。模型流量全部由 CPA
内置的 `openai-compatible-opendesign`、`codex`、`claude` 执行器处理。

- 插件 ID / 模块名 / 仓库：`cliproxyapi-opendesign-provider`
- 显示名称：OpenDesign；作者：fengwk；许可：MIT
- Go SDK 固定：`github.com/router-for-me/CLIProxyAPI/v8 v8.1.36`
- 真实宿主集成测试在 CLIProxyAPI `v8.1.37` 上通过（见 `tests/integration`）
- 认证标识：`opendesign`；chat 模式 provider key：`openai-compatible-opendesign`

## 能力与工作原理

```text
CPA 启动 / 凭据变更
   │
   ▼
插件 ParseAuth（只认领 type=opendesign 或 oauth_provider=opendesign 的文件）
   ├─ chat      → provider=openai-compatible-opendesign，base_url=<base>/v1，compat_name=opendesign
   ├─ responses → provider=codex，base_url=<base>/v1
   └─ messages  → provider=claude，base_url=<base>（不带 /v1）
   │
   ▼
ModelsForAuth（仅 OpenDesign 凭据）
   ├─ GET <base>/v1/models（Bearer api_key，走 CPA host HTTP 回调）
   ├─ 只注册 enabled != false 且支持文本输出的模型
   ├─ 60 分钟轻量检查 + 页面“刷新模型”；仅列表变化时递增 model_revision
   └─ 其他 provider 的凭据返回不匹配的 provider，保留其原生模型
   │
   ▼
CPA 内置执行器转发模型流量（插件完全不参与）
```

- **不刷新 token**：OpenDesign 的 key 不可刷新；`RefreshAuth` 对 OpenDesign 凭据是安全空操作，
  对其它 provider 凭据不做任何破坏性修改。
- **原生凭据共存**：`ModelsForAuth` 会对真实 codex / claude 凭据调用，插件返回不匹配的
  provider（`opendesign-none`），CPA 继续保留它们的原生模型，文件保持逐字节不变。
- **宿主重写**：CPA 会把 auth 文件的 `type` 改写为运行时 provider，但保留
  `oauth_provider: "opendesign"` 与其它字段；插件在 `type=opendesign` 或
  `oauth_provider=opendesign` 时都认领该凭据。
- **保留字段**：`disabled`、`prefix`、`proxy_url`、`weight`、`priority`、`note`、`label`
  在重新登录与模式切换时保持不变。

## 账号模式

模式保存在 auth 文件的 `mode` 字段；缺失视为 `chat`，非法值在解析时报错。可在管理页面
即时切换，无需重启 CPA。

| 模式 | CPA provider | `base_url` | 额外属性 | 上游实际路径 |
| --- | --- | --- | --- | --- |
| `chat`（默认） | `openai-compatible-opendesign` | `<base-url>/v1` | `compat_name=opendesign`、`provider_key=openai-compatible-opendesign` | `/v1/chat/completions` |
| `responses` | `codex` | `<base-url>/v1` | 无 | `/v1/responses` |
| `messages` | `claude` | `<base-url>` | 无 | `/v1/messages` |

所有模式的 auth 属性都包含 `api_key`、`auth_kind=apikey`。凭证提供方声明为
`[openai-compatible-opendesign, codex, claude]`。

**取舍与限制**

- `responses` / `messages` 复用 CPA 内置 `codex` / `claude` 执行器，因此会与同 provider
  的原生账号共享 CPA 的 provider 级冷却、重试与限流配置（包括
  `cliproxyapi-concurrency-limit` 的 provider 级并发上限）。
- OpenDesign 没有 `/responses/compact` 接口，上游也不支持 Responses websocket，三种模式都一样。
- CPA 可以把三种客户端请求格式（OpenAI Chat、OpenAI Responses、Anthropic Messages）
  互相转换后交给任一模式的上游；流式与非流式都可用。
- `prefix` 字段由 CPA 统一处理（模型 ID 变为 `<prefix>/<model>`），适合在同一 CPA 中
  同时放多个模式或多个账号。

## 安装

### 插件商店（推荐）

在 CPA 的 `config.yaml` 中加入插件商店源，然后在 CPA 插件商店安装 **OpenDesign**：

```yaml
plugins:
  enabled: true
  dir: "plugins"
  store-sources:
    - "https://raw.githubusercontent.com/fengwk/cliproxyapi-opendesign-provider/main/registry.json"
  configs:
    cliproxyapi-opendesign-provider:
      enabled: true
      base-url: "https://amr-link.open-design.ai"
      account-api-url: "https://amr-api.open-design.ai"
```

### 手动安装

```bash
make build
# 将 dist/<goos>/<goarch>/cliproxyapi-opendesign-provider.so（macOS 为 .dylib）
# 复制到 <cpa>/plugins/<goos>/<goarch>/
```

完整配置示例见 `config.example.yaml`。

### 配置项

`plugins.configs.cliproxyapi-opendesign-provider`：

| 配置项 | 默认值 | 说明 |
| --- | --- | --- |
| `base-url` | `https://amr-link.open-design.ai` | 模型网关源站；`chat`/`responses` 追加 `/v1`，`messages` 不追加；模型目录为 `<base-url>/v1/models` |
| `account-api-url` | `https://amr-api.open-design.ai` | 账号 API 源站：设备登录、配额、登出 |

两个地址都只允许 `https`；`http` 仅允许回环地址（`localhost`、`127.0.0.1`、`[::1]`），
用于本地测试。未知配置键会导致配置被拒绝。

## 登录 OpenDesign 账号

### 设备授权登录

插件使用 OpenDesign CLI 的设备授权流程：

1. `POST /api/v1/cli/device-authorizations`（`capabilities.completionReceipt=true`、
   `cliVersion=0.1.10`、`profile=prod`，`host` 为 `"<主机名> (CLIProxyAPI)"`）。
2. 轮询 `POST /api/v1/cli/device-authorizations/{id}/token`，请求体固定
   `{"deviceSecret": "...", "claimRegistrationInvite": false}`。
3. 用户确认后拿到 `runtimeKey`（写入 `api_key`）、`controlKey`、`controlKeyId`、`user`、
   `apiUrl`、`linkUrl`。`apiUrl` / `linkUrl` 只接受 `open-design.ai` 域名的 https 地址
   （或配置的源站），否则丢弃并回退到 `account-api-url`。
4. **先安全写入 auth 文件，再发送 `POST .../complete`**。如果保存失败，插件立即调用
   `POST /api/v1/cli/logout` 撤销刚签发的 key，不会发送 `complete`。
5. 账号文件名由用户 ID 稳定派生：`opendesign-<sha256("opendesign-user:" + user id) 前 16 字节 hex>.json`。
   同一用户重新登录会更新同一个文件，并保留 `mode`、`label`、`prefix`、`proxy_url`、
   `weight`、`priority`、`note`、`disabled` 等字段；新账号保存成功后撤销被替换的旧登录凭据。
6. 登录时记录非敏感过期字段：`expires_at`、`token_expiries`、`logged_in_at`。
7. 默认选择工作区遵循 OpenDesign 官方顺序：优先已保存的工作区，其次 `personal`，
   最后第一个有效工作区（活跃成员且 `lifecycleState != deleted`）。

CPA 原生登录路由也可用：

```bash
curl -H "Authorization: Bearer $CPA_MANAGEMENT_KEY" \
  "http://127.0.0.1:8317/v0/management/opendesign-auth-url?mode=chat"
# 返回 {status, url, state}，随后轮询：
curl -H "Authorization: Bearer $CPA_MANAGEMENT_KEY" \
  "http://127.0.0.1:8317/v0/management/get-auth-status?state=$STATE"
```

> 宿主行为说明：CPA 的 `/v0/management/opendesign-auth-url` 响应只返回 `url` 与 `state`，
> 不回传 `user_code`。因此**验证码由插件自己的管理页面显示**（页面调用插件登录接口，
> 展示激活地址与验证码，并自动轮询状态）。

### 管理页面登录

打开 `/v0/resource/plugins/cliproxyapi-opendesign-provider/ui`（CPA 管理面板菜单
**OpenDesign**）：

- 首次使用在独立登录页输入 CPA 管理密钥；验证成功后才保存。勾选“记住登录（仅限可信设备）”
  时保存在本插件按插件 ID 与反向代理前缀隔离的 `localStorage` 命名空间，不勾选仅保存在当前
  标签页 `sessionStorage`，存储不可用时退回页面内存并显示警告。再次打开页面会先验证已保存密钥：
  401 清除并返回登录，403、网络错误或 5xx 保留凭据并允许手动重试。
- “账号”页提供账号统计、筛选与账号列表：切换模式、启用/停用、刷新模型、按需查看配额、
  退出 OpenDesign 账号以及删除账号文件（需确认）。
- 点击“登录 OpenDesign”打开设备登录对话框：选择模式并点击“开始登录”后显示**验证码**与
  **激活地址**；页面按接口返回的间隔轮询登录状态，可随时“刷新状态”或“取消登录”，登录过期后
  需重新开始。关闭对话框会停止轮询并取消服务端登录会话。确认成功后账号自动写入 CPA，
  页面刷新账号列表。
- “导入 API key”对话框支持每行一个 key，并分别显示导入、重复、无效与失败数量。
- “设置”页可退出管理登录；退出管理登录会清除本插件在所有浏览器存储中的管理密钥。

## 导入 API key

管理页面“导入 API key”支持批量导入（每行一个，最多 100 个）：

- 只接受以 `sk-amr-` 开头的安全 token；
- 重复 key（包括本批次内重复与已存在账号）会被拒绝，不覆盖已有账号；
- 可选备注 `label` 与账号模式 `mode`；
- 文件名 `opendesign-key-<sha256("opendesign-key:" + key) 前 16 字节 hex>.json`；
- **仅导入 API key 的账号没有配额信息**（没有 controlKey，也不会调用登出撤销）。

## 配额

配额只使用 `controlKey` 作为 `Authorization: Bearer <controlKey>` 访问账号 API，
**从不用模型 `api_key` 访问账号 API**，且只发 `GET` 请求，绝不调用支付、充值或重置接口。

1. `GET /api/v1/workspaces`（一次工作区目录探测，按官方顺序选工作区）。
2. 主数据源：`GET /api/v1/workspaces/{id}/billing/funding-check`
   - 读取 `codingPlan.windows`（`18000` 秒 → 5 小时窗口，`604800` 秒 → 7 天窗口，
     用 `big.Int`/`big.Rat` 精确计算剩余比例，避免大整数在 float64 下坍缩成 0/1）与
     `balanceUsd`；
   - 校验 `schemaVersion=1`、`workspaceId`、`workspaceMemberId`、套餐等级
     (`go/plus/pro/max`)、credits 为非负整数字符串且 `remaining <= limit`。
3. `funding-check` 返回 **404** 时回退到 `GET /api/v1/workspaces/{id}/billing/snapshot`
   （`designPlanWindows` + `wallet.balanceUsd`）。
4. **计费接口 401/403 不等于登录过期**：收到计费 401/403 时，插件**只再调用一次**
   `GET /api/v1/workspaces` 做判断：
   - 只有工作区目录返回 API 401 才报 `sign_in_expired`；
   - 工作区目录正常、403、网络拦截或 5xx→ 返回 `quota_temporarily_unavailable`，并保留上次
     成功结果作为 stale 展示。
5. 未知数据保持未知：缺失的窗口、余额或套餐不会显示为 0% / 100% / $0。
6. 30 秒内存缓存；页面“刷新配额”可强制刷新。
7. 错误码：`not_signed_in`（仅 API key 账号）、`sign_in_expired`、
   `quota_temporarily_unavailable`、`unsupported_auth`。
8. **controlKey 过期不会停用模型调用**：配额失败只影响配额展示，不影响 auth 文件的
   模型路由；模型调用继续使用 `api_key`。
9. `SupportedProviders` 只声明 `["openai-compatible-opendesign"]`。CPA 统一入口
   `POST /v0/management/quota/fetch` 对 chat 模式 OpenDesign 账号返回配额，对真实
   codex/claude 账号直接拒绝；`responses`/`messages` 模式请用插件页面，或在请求体中指定 `plugin_id: "cliproxyapi-opendesign-provider"`。

## 管理页面与接口

- 资源页面（公开、无密钥）：`/v0/resource/plugins/cliproxyapi-opendesign-provider/ui`，
  菜单名 **OpenDesign**。页面为中文、无框架、无内联脚本/样式，符合严格 CSP
  （`default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self';
  frame-ancestors 'self'; base-uri 'none'; form-action 'none'`），所有数据都用
  `textContent` / DOM API 渲染。
- 页面首次使用需输入 CPA 管理密钥；密钥只随 `Authorization: Bearer` 发送。仅在验证成功后
  按登录时选择保存：勾选“记住登录（仅限可信设备）”时使用本插件按插件 ID 与反向代理前缀
  隔离的 `localStorage` 命名空间；不勾选时仅使用当前标签页 `sessionStorage`；存储不可用时
  仅保留在页面内存并显示警告。退出管理登录会清除本插件命名空间及旧版会话键。
  OpenDesign API key、设备密钥与登录会话 ID 不写入浏览器存储、页面文本或日志。
- 账号列表展示：备注/文件名、模式下拉、模型数量、登录/停用状态；配额在配额对话框中按需
  展示（套餐、余额、工作区、5 小时 / 7 天剩余比例与重置时间，支持强制刷新与过期提示）；
  支持启用/停用、刷新模型、查看配额、退出 OpenDesign 账号、删除账号文件。
- 退出 OpenDesign 账号（行操作）会请求 OpenDesign 撤销登录并清除本地 controlKey 和额度缓存，
  模型 API key 仍保存在 CPA；退出管理登录（设置页）只清除本页面的 CPA 管理密钥，两者不同。
  如需彻底移除账号，请先退出 OpenDesign 账号再删除，单独删除文件不会撤销上游登录。
- 切换模式通过 CPA `host.auth.save` 重新解析账号并切换执行器，不能只修改 `mode` 元数据。
- 启用/停用、删除账号直接使用 CPA 自带的 `/v0/management/auth-files` 接口。
- 插件自己的管理接口（需 CPA 管理密钥）：
  - `GET/PATCH /v0/management/plugins/cliproxyapi-opendesign-provider/accounts`
  - `POST /v0/management/plugins/cliproxyapi-opendesign-provider/keys`
  - `POST /v0/management/plugins/cliproxyapi-opendesign-provider/accounts/login`
  - `GET /v0/management/plugins/cliproxyapi-opendesign-provider/accounts/login/status?id=...`
  - `POST /v0/management/plugins/cliproxyapi-opendesign-provider/accounts/login/cancel`
  - `POST /v0/management/plugins/cliproxyapi-opendesign-provider/accounts/refresh-models`
  - `POST /v0/management/plugins/cliproxyapi-opendesign-provider/accounts/signout`
  - `POST /v0/management/plugins/cliproxyapi-opendesign-provider/accounts/quota`
- **安全边界**：只有静态页面资源是公开的；`api_key`、`control_key` 永不出现在页面 JSON、
  管理接口响应、错误消息或日志中，也不会出现在 CPA `GET /v0/management/auth-files`
  的列表响应中。CPA 重写后的 auth 文件仍以 `0600` 权限保存密钥。

## 与 cliproxyapi-concurrency-limit 配合使用

- `responses` 模式的 OpenDesign 账号使用 `codex` provider，`messages` 模式使用 `claude`
  provider，因此 `cliproxyapi-concurrency-limit` 中按 provider 配置的 `codex` / `claude`
  并发上限会同时作用于 OpenDesign 账号与原生 codex/claude 账号。若希望单独限制 OpenDesign，
  可为其设置独立 `prefix` 并通过凭据级 `auths["<文件名>"]` 配置覆盖，或使用 `chat` 模式
  （provider 为 `openai-compatible-opendesign`，可单独配置 provider 上限）。
- 插件本身不参与并发限制；它只注册凭据与模型，不拦截请求。
- **controlKey 敏感**：登录账号的 `control_key` 保存在 auth 文件中（`0600`），用于配额与
  登出撤销；不要分享 auth 文件，也不要把 controlKey 放进日志或公开仓库。仅导入 API key
  的账号没有 controlKey，无法查看配额。
- 退出登录会调用 OpenDesign `POST /api/v1/cli/logout` 撤销 controlKey；删除账号文件不会
  自动撤销已签发的 controlKey，建议先“退出登录”再“删除”。

## 开发与验证

```bash
make test         # go vet + gofmt 检查 + go test + node UI 测试
make race         # go test -race
make static       # 交付物静态检查 + 打包脚本回归 + release 资产校验
make build        # 构建原生插件到 dist/<goos>/<goarch>/
make package      # 打包当前平台插件 zip
make clean        # 清理 dist/

# 真实宿主集成测试（需要已构建的 CPA 二进制；缺少 CPA_BINARY 时直接失败，不会静默跳过）
CPA_BINARY=/abs/path/cli-proxy-api make integration
```

构建真实宿主二进制到临时目录（不修改 CPA 仓库）：

```bash
bash scripts/build-cpa-host.sh v8.1.37 /tmp/cpa/cli-proxy-api
```

### 测试清单

- **Go 单元测试**（`internal/plugin/*_test.go`，`-race` 通过）：
  - 配置解析/URL 校验、模式到 provider/base_url 映射、账号 URL 白名单；
  - `ParseAuth` 认领规则、重写后认领、保留字段、`Metadata` 不泄漏密钥、`RefreshAuth` 无操作；
  - 模型列表过滤/字段映射/摘要、仅在变化时保存 revision、启动失败退避、保留 last-good；
  - 配额：`funding-check` 主数据源、大整数精确比例、缺省未知、404 → snapshot、
    计费 401/403 仅一次工作区探测、过期 vs 临时不可用、stale last-good、拒绝非 OpenDesign 凭据、
    `SupportedProviders` 仅 chat provider；
  - 登录：设备授权请求、host 名、`claimRegistrationInvite=false`、先保存后 complete、
    保存失败撤销、重新登录保留字段、denied/expired/cancelled/取消、会话过期；
  - 管理路由：账号列表无密钥、批量导入与重复拒绝、配额/刷新模型/登出、
    CSP 响应头。
- **Node UI 测试**（`internal/web/ui.test.cjs`）：
  - 端点前缀推导、存储命名空间隔离、安全上下文、key 解析/去重、配额与登录视图规范化、主题桥接、
    静态资源安全约束；
  - 伪 DOM 流程：记住/仅当前标签页/内存回退与验证成功后保存、会话恢复、401 清除、
    403/网络/5xx 保留并手动重试、退出清除全部及旧版键、过期响应忽略；账号列表/统计/筛选、
    模式切换、配额对话框与过期/错误状态、批量导入计数与部分失败、设备登录验证码/激活地址/
    轮询/刷新/取消/过期/关闭取消、启用停用、刷新模型、退出 OpenDesign 账号、删除确认、
    主题切换、嵌入主题与不安全上下文禁用。
- **真实宿主集成测试**（`tests/integration`，`//go:build integration`，需要 `CPA_BINARY`）：
  - 三种模式的上游路径与 Bearer；三种客户端格式（Chat/Responses/Messages）× 流式/非流式
    共 18 种组合；
  - 账号使用后宿主重写、重启后仍可用、文件权限 `0600`；
  - 共存的原生 codex/claude 文件保持原生模型、逐字节不变、不向 mock 发送其 token；
  - 模式切换无需重启即生效；模型列表变化经“刷新模型”后宿主重新注册；
  - 登录端到端、保存先于 `/complete`、重新登录更新同一文件并保留字段；
  - 登录 denied/expired/cancelled、用户取消；CPA 原生 `opendesign-auth-url` +
    `get-auth-status` 登录流程；
  - 配额主数据源、404 → snapshot、计费 403 临时不可用 + stale、401/工作区探测过期、
    过期 controlKey 不影响模型调用、真实 codex 账号被 `quota/fetch` 拒绝；
  - 批量导入 API key 与重复拒绝；仅 API key 账号无配额；
  - 仅静态资源公开、管理接口需要管理密钥、管理响应与宿主日志均不含密钥。

## 许可与第三方声明

本项目使用 MIT 许可。第三方组件与参考实现见 `THIRD_PARTY_NOTICES.md`。
