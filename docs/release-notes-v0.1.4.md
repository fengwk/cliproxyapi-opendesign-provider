## Provider 更名为 `opendesign`

- CPA 认证文件中的 `openai-compatible-opendesign` 现在显示为 `opendesign`。旧账号自动迁移，保留原有设置，无需重新登录。
- 模型请求仍由 CPA 内置执行器处理。已在 CPA v8.1.37 上使用模拟上游验证登录、模型调用、配额查询、旧账号迁移和重启恢复。

**升级提示：** 如果使用 `cliproxyapi-concurrency-limit` 的 provider 限制，请将 `providers` 下的 `openai-compatible-opendesign` 改为 `opendesign`，否则旧规则不会匹配。
