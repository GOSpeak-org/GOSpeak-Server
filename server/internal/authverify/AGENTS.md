# authverify 模块

传输无关（不依赖 gin）的 access token 校验，HTTP 中间件与 WS 升级共用。

## 文件

| 文件 | 内容 |
|------|------|
| `verify.go` | `Dependencies` / `Configure` / `VerifyAccessToken` / `InvalidateTokenVersion` + token 版本短 TTL 缓存 |
| `verify_test.go` | token 校验、黑名单 fail-closed、版本失效、缓存测试 |

## 约定

- 依赖（`BlacklistChecker` / `TokenVersionChecker`）由组合根 `Configure` 注入；测试缝用 `SetTokenVersionChecker`。
- 校验签名、token_type=access、user_uuid、过期、黑名单、TokenVersion；失败码与旧 middleware.VerifyToken 保持一致。
- 黑名单查询出错 fail-closed（`INTERNAL_ERROR`），不得当作未吊销放行。
- 改密/改角色后组合层调用 `InvalidateTokenVersion` 清除缓存。
- 不 import gin / middleware / handler / ws；HTTP 上下文与 WS 握手逻辑留在调用方。
