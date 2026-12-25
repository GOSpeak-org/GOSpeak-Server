# scripts — 工程门禁与发布脚本

Node 原生脚本（仅用 `node:*` 内置模块，零第三方依赖）。
发布命名 / 版本校验 / Release 正文 / CHANGELOG 脚本已统一到根仓 `scripts/release/`，本仓不再声明版本。

## 文件

| 脚本 | 作用 | 门禁位置 |
|------|------|----------|
| `dev-livekit.sh` | 本地 LiveKit 开发启动（宿主机二进制 `.local/bin/livekit-server`） | 手动 |

> 前端与客户端门禁（UI token / 圆角 / hook-deps / 桌面桥 / 移动桥 / gomobile 绑定）随三仓拆分归 GOSpeak-Client 仓的 `scripts/`，本仓不再维护；本仓 CI `lint` 只跑 `go vet`，`deploy/init.sh --check` 由根仓 CI 运行。

## 约定

- 版本单一事实源与发布脚本统一在根仓：`.github/versions/*.yaml`、`scripts/release/`；改发布脚本到根仓改并跑根仓 `release:test`。
- `server/package.json` 的 `version:check` 在 monorepo 内委托根仓 `scripts/release/check-version.mjs`。
- `dev-livekit.sh` 依赖本地编译的 LiveKit 二进制，找不到时会打印编译指引。
