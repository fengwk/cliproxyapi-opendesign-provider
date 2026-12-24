# v0.1.1

首个公开版本：`cliproxyapi-opendesign-provider`（显示名称 **OpenDesign**）——
CLIProxyAPI 的薄型 OpenDesign Cloud 插件，只声明 `auth_provider`、`model_provider`、
`quota_provider`、`management_api`，模型流量由 CPA 内置执行器处理。

`v0.1.0` 未通过发布校验，未生成正式发布包。本版切换模式时通过 CPA `host.auth.save` 重新解析凭据并切换执行器。

## 新增

- **账号注册**
  - 认领 `type=opendesign` 或 `oauth_provider=opendesign` 的 auth 文件；宿主把 `type`
    改写为运行时 provider 后仍可识别。
  - 三种账号模式：`chat`（默认，`openai-compatible-opendesign`，`base_url=<base>/v1`，
    `compat_name=opendesign`、`provider_key=openai-compatible-opendesign`）、
    `responses`（`codex`，`base_url=<base>/v1`）、`messages`（`claude`，`base_url=<base>`）。
  - 模式可在管理页面切换，几秒内生效，无需重启；`disabled`、`prefix`、`proxy_url`、`weight`、
    `priority`、`note`、`label` 等字段在切换与重新登录时保留。
  - `RefreshAuth` 安全空操作（不刷新不可刷新的 key，也不破坏其它 provider 的凭据）。
- **设备授权登录**
  - 使用 OpenDesign CLI 设备授权接口；请求体带 `capabilities.completionReceipt=true`、
    `cliVersion=0.1.10`、`profile=prod`、host 为 `"<主机名> (CLIProxyAPI)"`；
    token 轮询固定 `claimRegistrationInvite=false`。
  - 先保存 auth 文件再发送 `/complete`；保存失败立即 `POST /api/v1/cli/logout` 撤销。
  - 账号文件名按用户 ID 稳定派生（`opendesign-<hash>.json`），重新登录更新同一文件。
  - 记录 `api_url`、`link_url`（仅 `open-design.ai` https 或配置源站）、`workspace_id`、
    `workspace_name`（按官方 `pickDefaultWorkspace` 顺序）、`logged_in_at`、`expires_at`、
    `token_expiries` 等非敏感字段。
  - CPA 原生 `/v0/management/opendesign-auth-url` + `/v0/management/get-auth-status`
    流程可用；插件管理页面自行显示验证码与激活地址并轮询/取消。
- **API key 批量导入**
  - 仅接受 `sk-amr-` 前缀，最多 100 个/次，可选备注与模式，重复 key 拒绝且不覆盖；
    仅 API key 的账号没有配额信息。
- **模型目录**
  - 通过 CPA host HTTP 回调读取 `<base>/v1/models`（Bearer `api_key`）；只注册
    `enabled != false` 且支持文本输出的模型；映射上下文长度、最大输出、输入模态、
    reasoning → `low/medium/high`。
  - 60 分钟轻量检查 + 页面“刷新模型”；仅列表变化时通知 CPA 重新登记；
    启动失败按退避重试；保留内存 last-good；避免保存循环。
  - 对非 OpenDesign 凭据返回不匹配的 provider，保留原生 codex/claude 模型。
- **配额**
  - 仅用 `controlKey` Bearer 访问账号 API，只发 GET。
  - 主数据源 `billing/funding-check`（`codingPlan.windows` 5h/7d + `balanceUsd`，大整数
    精确比例，未知数据不伪造 0%/100%）；404 回退 `billing/snapshot`。
  - 计费 401/403 不等于过期：再探测一次 `/api/v1/workspaces`，只有工作区 API 返回 401 才报登录过期。其他失败保留上次成功的额度并标明已过期。
  - 30 秒缓存，页面可强制刷新；`SupportedProviders` 仅
    `["openai-compatible-opendesign"]`；`POST /v0/management/quota/fetch` 对 chat 账号
    返回配额、对真实 codex/claude 凭据拒绝；controlKey 过期不影响模型调用。
- **管理页面与安全**
  - 中文、无框架、严格 CSP、仅静态资源公开；菜单 **OpenDesign**。
  - 账号列表、模式下拉、模型数量、配额条与重置时间、余额、启用/停用、刷新模型、
    退出登录、删除；登录面板显示验证码与激活地址并支持取消。
  - `api_key` / `control_key` 不出现在页面 JSON、管理响应、错误消息或宿主日志中；
    auth 文件权限保持 `0600`。
- **交付与验证**
  - `Makefile`：`test`、`race`、`static`、`build`、`integration`、`package`、`clean`。
  - Go 单元测试（`-race`）、Node UI 测试、静态交付检查、真实宿主集成测试
    （`//go:build integration`，缺少 `CPA_BINARY` 直接失败，不静默跳过）。
  - CI（linux/amd64、linux/arm64、darwin/arm64 原生构建 + 真实宿主 v8.1.37）、
    手动发布工作流（仅 Linux 归档也能发布、已发布资产不覆盖）。

## 已知限制与宿主行为

- CPA 原生 `/v0/management/opendesign-auth-url` 响应只返回 `url` 与 `state`，不包含
  `user_code`；验证码需由插件页面显示。
- CPA 会把 auth 文件 `type` 改写为运行时 provider（`openai-compatible-opendesign`、
  `codex` 或 `claude`）；插件依赖保留的 `oauth_provider: "opendesign"` 与文件名继续认领。
- `responses` / `messages` 模式与原生 codex/claude 账号共享 provider 级冷却、重试与并发
  限制；不支持上游 `/responses/compact` 与上游 WebSocket 直连。
- 仅导入 API key 的账号没有配额信息；删除 auth 文件不会自动撤销 controlKey，请先“退出登录”。退出后 CPA 本地仍保留模型 API key。
- 配额展示只读，不支持重置/充值/支付。
