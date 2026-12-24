# cliproxyapi-opendesign-provider

在 [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)（CPA）中使用 OpenDesign 账号：在 CPA 面板登录，调用模型，查看额度。

## 安装

在 CPA 的 `config.yaml` 中加入插件源，然后在插件商店安装 **OpenDesign**：

```yaml
plugins:
  enabled: true
  store-sources:
    - "https://raw.githubusercontent.com/fengwk/cliproxyapi-opendesign-provider/main/registry.json"
```

也可以运行 `make build`，把 `dist/<goos>/<goarch>/` 下的动态库复制到 `<plugins.dir>/<goos>/<goarch>/`。

## 使用

1. 打开 CPA 面板的 **OAuth 登录**，选择 **OpenDesign**，在浏览器中确认。
2. 账号出现在 **认证文件** 页，可在这里启用、停用或删除。
3. 在 **配额管理** 页查看套餐、余额，以及 5 小时和 7 天的剩余额度。

客户端可以使用 Chat Completions、Responses 或 Messages 接口。CPA 会统一转换为 OpenDesign 官方客户端所用的 Chat Completions，图片和工具调用都支持。

需要注意：

- OpenDesign 没有刷新令牌。登录失效后请重新登录，同一用户会更新原账号，并保留备注、优先级等设置。
- 登录账号支持 CPA 的 OAuth 模型别名，提供商选择 `opendesign`。仅导入 API Key 的账号仍使用原模型名，不能查看额度。
- 在 CPA 删除账号不会撤销 OpenDesign 的登录，CPA 删除账号时不会通知插件。
- 模型列表在启动、登录和账号变更时更新，之后每小时检查一次；获取失败会自动重试。

## 配置

通常不需要修改。`plugins.configs.cliproxyapi-opendesign-provider` 支持：

| 配置项 | 默认值 | 用途 |
| --- | --- | --- |
| `base-url` | `https://amr-link.open-design.ai` | 模型接口 |
| `account-api-url` | `https://amr-api.open-design.ai` | 登录和额度接口 |

地址必须使用 `https`，只有本机地址可以使用 `http`。完整示例见 [config.example.yaml](config.example.yaml)。

## 从 v0.1.3 及更早版本升级

- **如果曾在 CPA 中刷新过被识别为 `codex` 或 `claude` 的 OpenDesign 账号配额，请在 OpenDesign 撤销相应 Key，升级后重新登录。** 旧版面板可能已将模型 Key 发给对应厂商。自动迁移不会撤销旧 Key。
- 不再区分 Chat、Responses、Messages 模式。旧账号自动迁移为 `opendesign`。如果使用 `cliproxyapi-concurrency-limit`，请将 `providers` 中的 `openai-compatible-opendesign` 改为 `opendesign`。
- 插件不再有自己的页面，批量导入 API Key、手动刷新模型和页面内退出登录也随之移除。

## 兼容性

- 使用 CPA SDK v8.1.36，在 CPA v8.1.37 上验证。上游不提供 `/responses/compact` 和 Responses websocket。
- CPA 管理接口 `POST /v0/management/quota/fetch` 需要 `auth_index`。插件用登录时的 `controlKey` 查额度，单独导入的 `sk-amr-` 模型 Key 不能查额度。
- 请求模型时使用账号保存的工作区 ID；没有指定工作区时使用个人默认工作区。查不到对应工作区时，不显示其他工作区的额度。

## 安全

- 账号文件权限为 `0600`，其中包含模型 Key 和账号 Key，请勿分享。
- 模型 Key 只发给模型接口，账号 Key 只发给登录和额度接口；两者都不会写入日志。

## 开发

```text
main.go               C ABI 入口
internal/plugin       响应 CPA 调用：登录、模型登记、额度、后台任务
internal/opendesign   OpenDesign 接口客户端，不依赖 CPA
internal/accountfile  账号文件的读取与生成
internal/legacy       v0.1.x 账号文件升级，可整体删除
```

依赖方向：`plugin` → `opendesign`、`accountfile`、`legacy`；`legacy` → `accountfile`。

```bash
make test      # 静态检查和单元测试
make race      # 竞态检查
make static    # 打包与发布检查
bash scripts/build-cpa-host.sh v8.1.37 /tmp/cpa/cli-proxy-api
CPA_BINARY=/tmp/cpa/cli-proxy-api make integration   # 在真实 CPA 上测试
```

## 许可

MIT。第三方组件见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)。
