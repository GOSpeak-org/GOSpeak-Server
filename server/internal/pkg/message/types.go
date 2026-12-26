// Package message 存放跨层共享的消息 Actor，避免 signal 反向依赖 service。
// 消息 wire DTO 的唯一事实源是 internal/protocol。
package message

// Actor 区分展示/作者身份与稳定用户 UUID。
// 域成员关系必须用 UserUUID 校验；AuthorID 保持为用户名。
type Actor struct {
	Identity string
	UserUUID string
}
