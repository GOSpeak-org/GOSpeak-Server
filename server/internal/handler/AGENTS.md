# handler 模块

HTTP 请求处理层：参数绑定与校验、调用 service、按统一格式返回。

## 子包

按与 service 对齐的业务域垂直拆分，每个子包独立成 Go package：

| 子包 | 职责 |
|------|------|
| `account` | 认证、用户、角色、权限、邮件配置与验证、审计、push token |
| `domain` | 域、域布局、邀请、入域审核 |
| `chat` | 消息、会话、公告、禁言 |
| `room` | 房间、房间布局、SFU 配置、信令 webhook |
| `infra` | 存储（含对象上传）、插件、监控、系统更新 |
| `shared` | 公共辅助：参数绑定、上下文提取、审计身份、Cookie 配置、域权限判定；`shared/testutil` 子包放测试断言（不参与生产构建） |
| `integration` | 跨子包的行为测试（bind 统一、审计分页） |

依赖单向：业务子包 → `shared`；业务子包之间不互相 import。router 装配时 import 多个 handler 子包，别名统一用 `hAccount` / `hDomain` / `hChat` / `hRoom` / `hInfra` 避免与 service 子包同名冲突。

## 约定

- 方法签名固定 `func (h *XxxHandler) Name(c *gin.Context)`，**无返回值**。
- 成功用 `pkg.Success(c, data)`；业务错误 `pkg.HandleError(c, err)`；参数错误 `pkg.Fail(c, pkg.INVALID_PARAMS, ...)`。
- **不写业务逻辑**：校验入参格式后即调用 service，领域规则留在 service。
- 不在 handler 里分支 SFU provider——统一走 `sfu.Provider` 抽象，按 `ErrSFUNotSupported` 降级。
- 敏感字段（密码等）JSON tag 用 `json:"-"`，不要出现在响应里。

## signal_handler 要点

- `LivekitWebhook`：先验签（失败 → `TOKEN_WRONG`；未配置 → `SFU_NOT_CONFIGURED`），再投递到 jobs；签名校验不可省略。
- `ListParticipants` 与 `ListRooms` 一样：上游 SFU 出错时走 `pkg.HandleError(c, err)`，不得把故障伪装成「房间无人」的空数组。回归测试见 `signal_handler_test.go` 的 `TestListParticipants_SFUError`。

## 测试

handler 单测与源码同包（`*_test.go`），用 `rt`/`gin.TestContext` 构造请求；跨层行为放 `test/` 集成测试。
