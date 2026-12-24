## 修复 OpenDesign OAuth 模型别名不生效

- 登录账号不再误标为 API Key 账号，CPA 会应用 `opendesign` 下的 OAuth 模型别名。修复调用别名时返回 `400 model_not_found` 的问题。
- 升级后无需重建别名或重新登录。若仍显示旧模型列表，请重启 CPA 重新加载账号。
- 仅导入 API Key 的账号继续使用原模型名，不应用 OAuth 别名。
