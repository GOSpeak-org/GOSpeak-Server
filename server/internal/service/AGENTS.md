# service 模块

业务逻辑层：协调 repository 与外部抽象（SFU / AuthState / Bus / 存储 / 邮件），是唯一编写领域规则的地方。

## 子包

按业务域垂直拆分，每个子包是独立 Go package：

| 子包 | 职责 | 主要文件 |
|------|------|----------|
| `account` | 认证、用户、权限、邮件配置与验证 | `auth_service` `oauth_service` `user_service` `permission_service` `role_service` `casbin` `email_*` `push_token_service` |
| `domain` | 域、域布局、邀请与入域审核 | `domain_service` `domain_layout_service` `domain_casbin` `user_group_service` `invite_service` `invite_join_service` `join_request_service` `invite_code` |
| `chat` | 消息、会话、公告与禁言 | `message_service` `message_history` `message_mutation` `message_jobs` `conversation_service` `announcement_service` `mute_service` |
| `room` | 房间、房间布局与 SFU 配置 | `room_service` `room_layout_service` `sfu_service` `sfu_config_service` |
| `infra` | 存储配置、插件与系统更新 | `storage_service` `plugin_service` `system_update_service` |
| `events` | 内部事件常量与 payload 别名（`internal/protocol` 的单一事实源出口）+ 共享 `CacheBus` 接口 | `events.go` |
| `testutil` | 子包测试共用的断言辅助（不参与生产构建） | `errors.go` |

依赖方向单向：`chat → domain → account`，`room` / `infra` 独立；`events` 与 `testutil` 无业务依赖。**禁止反向 import**，跨子包引用领域事实通过构造函数注入，不直接调对包子函数。

## 约定

- **返回 `*pkg.AppError`**（`pkg.NewAppError(code, msg)`）。历史代码中仍有少量 `fmt.Errorf` 返回，属遗留；新增代码必须用 AppError，不要继续扩散。
- **不感知 HTTP**：禁止 import `gin`、禁止出现 `*gin.Context`。需要请求上下文时传 `context.Context`。
- **跨表写入用事务**：邀请码兑换 + 入域等必须原子（见 repository `tx.go`）。
- **领域规则写在这里**，不要固化进 repository 的 SQL，也不要在 handler 里判断。
- **事件常量**：`events` 子包只是 `internal/protocol` 的别名，新代码直接引用 `protocol.EventXxx`，不要新增字符串字面量。
- **异步任务**走 `internal/jobs`（聊天持久化 `ChatPersister`、禁言到期扫描），service 只暴露接口。

## 易错点

- 禁言是**用户级**语义：允许收听、禁止发布本地音轨；不存在房间级禁言。
- SFU 只支持 LiveKit，`sfu_config_service` 对该约束是硬编码的；不要写「切换 provider」的新逻辑。
- 改密/角色变更要让 `TokenVersion` 失效（旧 token 立即不可用）。
- 跨子包需要密码哈希 / token 生成时，用 `account.HashPassword` / `account.GenerateTokenPairWithClaims` / `account.ValidateNewPassword`，不要复制账号规则到别的子包。
- 子包名 `domain` / `room` 容易与 handler 中的局部变量同名；import 时用 `domainsvc` / `roomsvc` 别名避免 shadow。
