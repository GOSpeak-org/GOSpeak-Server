# plugin 模块

GOSpeak 能力插件运行层：子进程监督、gRPC 注册/API/Hook、页面挂载与浏览器代理。宿主统一管理默认 Node 运行时，插件进程由运行时清单解析解释器。

## 职责与边界

- `manager.go` / `lifecycle.go`：插件安装、升级、重载、卸载、启停与退避重启；启动时按持久化状态恢复已启用插件。
- `api.go` / `hook.go` / `pageproxy.go` / `browser_proxy.go`：插件 API、Hook 推送与页面挂载；写操作委托现有 service 并以系统身份记录 `ActorKind=plugin` 审计（旁路）。
- 管理 HTTP 入口在 `internal/handler` 与 `internal/router/routes/plugin`；前端管理页在 Client 仓的 `web/src/pages/(app)/manage/plugins`。

## 单一事实源

- **`proxyrules` 是副本**：源实现在 GOSpeak-Client 仓的 `proxyrules/`（桌面与移动端 gomobile 共用），服务端 `internal/plugin/proxyrules/` 与之逐字节一致，由 `scripts/check-proxyrules-sync.mjs` 在 CI 与 lefthook `pre-push` 双重强制（漂移即红）。单仓内该脚本直接比对 `client/proxyrules` 工作区，因此改了客户端规则但没同步副本时，push 就会被拦下。改规则只能改客户端仓，再 `pnpm check:proxyrules:fix` 同步。
- **协议只认** `server/plugin/proto/plugin.proto`，Go 生成物在 `internal/plugin/gen/`（勿手改），JS SDK 副本由 Client 仓的 `packages/plugin-sdk/scripts/copy-proto.mjs` 同步（勿手改副本）。
- 错误码只认 `internal/pkg/errors.go`；gRPC 调用以标准 `codes` 返回，不在这里另造业务码。
- 管理 API 精确路由以 `internal/router/routes/plugin/routes.go` 为准，不在注释里复述清单。

## 契约与安全约束

- **运行时单一事实源**：宿主内置默认 Node 路径 `/opt/gospeak/runtimes/node/bin/node`（`defaultNodeBin`），官方镜像把 Node/npm 安装并软链到该路径；可选的 `<root>/runtimes.yaml` 仅用于覆盖或新增 `运行时名: 解释器绝对路径`，清单项必须绝对路径且存在，不从 PATH 回退。
- **插件契约**：`metadata.yaml` 声明 `runtime` 与 `command`，`command[0]` 必须等于 `runtime`，未知字段一律拒绝；`launch` 用清单解析的绝对路径替换 `argv[0]`，插件不得自带或绕过解释器。工作目录为插件目录，环境变量继承宿主并注入 `GOSPEAK_PLUGIN_CREDENTIAL` 与 `GOSPEAK_PLUGIN_STATE_DIR`。
- **依赖统一安装**：安装期由平台按 `runtime` 决定——`node` 有 `package-lock.json` 时执行 `npm ci`（优先清单 node 同目录的 npm），`python3` 有 `requirements.txt` 时执行 `pip install`。
- **持久化与恢复**：`<root>/runtime/state/_registrations.json` 同时保存启用状态与安装来源（source/url/ref/version）；`Manager.Start` 按此恢复启动已启用插件，单插件失败只记日志、不阻断其他插件。
- **根目录**：默认 `/app/plugins`，通过 `GOSPEAK_PLUGIN_ROOT` 覆盖。HTTP 安装来源为标准 `.tar.gz`（安全解压，拒绝路径穿越与符号链接成员），git 来源走 `git clone --depth 1`。
- 插件进程经本地 TCP 回环 gRPC 通信，凭据由一次性文件注入；插件注册后即可调用宿主能力，无需额外凭据或权限配置。
- **拉取即信任**：市场/GitHub/tarball 安装后，插件直接拥有宿主全部能力（解释器受运行时清单约束，但插件代码本身不受限）；无审核、无验签、无沙箱、无运行期权限边界。文档与管理页必须显著提示这一风险，来源由管理员自行甄别。
