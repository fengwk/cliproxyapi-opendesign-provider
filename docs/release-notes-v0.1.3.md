## 升级前请注意

旧版以 Codex 或 Claude 登记的 OpenDesign 账号，在 CPA 面板刷新配额时可能把模型 Key 发给对应厂商。如果刷新过，请先在 OpenDesign 撤销相关 Key，升级后重新登录。自动迁移不会替你撤销 Key。

## 变化

- 在 CPA 的「OAuth 登录」中选择 OpenDesign，在「认证文件」管理账号，在「配额管理」查看套餐、余额和使用窗口。移除独立插件页面及其管理 API，不再提供批量导入、手动刷新模型和上游退出按钮。
- 旧账号自动迁移为 `openai-compatible-opendesign`。仅有 API Key 的账号仍能调用模型，查看配额需要登录。删除认证文件不会撤销上游登录。
- 客户端仍可用 Chat、Responses 和 Messages。CPA 统一转为 Chat Completions，保留上游声明的图片能力，模型请求携带账号已保存的工作区 ID。
- 模型目录自动刷新，临时故障后重试。已在 CPA v8.1.37 上使用模拟 OpenDesign 服务验证。
