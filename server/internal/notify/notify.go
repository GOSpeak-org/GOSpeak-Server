// Package notify 提供服务端到客户端的定向推送原语。
//
// 传输复用现有 WebSocket：NotifyUser 投递到 fanout 伪房间 "__user:{uuid}"，
// 该房间的成员关系由 signal.Hub.OnConnect 建立、断连时清理。
//
// 能力边界：仅对在线连接可达。总线没有 user subject、没有 ack/offset，
// WAL 只覆盖「发布时 NATS 断线」且默认关闭。任何必须送达的通知
// 必须自带持久化 inbox（公告中心即如此），不能只依赖本包。
package notify

import (
	"context"
	"errors"
	"fmt"

	"GOSpeak/internal/pkg"
)

// UserRoomPrefix 是 fanout 中按用户定向投递的伪房间前缀。
//
// 同一个用户在 fanout 里有两个个人房间，Hub 连接时都会加入：
//   - "__user:{identity}"（用户名）：私聊 message 投递沿用历史语义；
//   - "__user:{user_uuid}"：服务端定向推送（域公告等）按 UUID 投递。
//
// 两处房间名必须都通过 UserRoom 生成，不要再手拼前缀。
const UserRoomPrefix = "__user:"

// UserRoom 返回 fanout 中的个人房间名。传 identity（用户名）或 user_uuid 均可，
// 二者对应不同的房间，Hub 会分别为连接登记。
func UserRoom(identityOrUUID string) string {
	return UserRoomPrefix + identityOrUUID
}

// EventBus 是本包依赖的最小发布面，由 bus.EventBus 满足。
type EventBus interface {
	PublishRoom(ctx context.Context, room, event string, payload interface{}) error
	PublishNamespace(ctx context.Context, event string, payload interface{}) error
}

// NotifyUser 向单个用户的全部在线连接推送。
// payload 必须传 struct / map / json.RawMessage；禁止传 []byte，
// 否则 Fanout 二次 marshal 后前端会收到 base64 字符串而非对象。
func NotifyUser(ctx context.Context, bus EventBus, userUUID, event string, payload interface{}) error {
	if bus == nil {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, "notify: nil event bus")
	}
	if userUUID == "" {
		return pkg.NewAppError(pkg.INVALID_PARAMS, "notify: empty user uuid")
	}
	if event == "" {
		return pkg.NewAppError(pkg.INVALID_PARAMS, "notify: empty event")
	}
	if _, isBytes := payload.([]byte); isBytes {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, "notify: payload must not be []byte")
	}
	if err := bus.PublishRoom(ctx, UserRoom(userUUID), event, payload); err != nil {
		return fmt.Errorf("notify user %s: %w", userUUID, err)
	}
	return nil
}

// NotifyUsers 向一批用户逐一投递同一事件（如域公告发布时通知全部成员）。
// 公共入参只校验一次，空 UUID 项跳过；单个用户失败不影响其余用户，
// 所有失败按 errors.Join 合并返回，调用方按一次错误记录即可。
func NotifyUsers(ctx context.Context, bus EventBus, userUUIDs []string, event string, payload interface{}) error {
	if bus == nil {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, "notify: nil event bus")
	}
	if event == "" {
		return pkg.NewAppError(pkg.INVALID_PARAMS, "notify: empty event")
	}
	if _, isBytes := payload.([]byte); isBytes {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, "notify: payload must not be []byte")
	}
	var errs []error
	for _, userUUID := range userUUIDs {
		if userUUID == "" {
			continue
		}
		if err := bus.PublishRoom(ctx, UserRoom(userUUID), event, payload); err != nil {
			errs = append(errs, fmt.Errorf("notify user %s: %w", userUUID, err))
		}
	}
	return errors.Join(errs...)
}

// NotifyAll 向所有在线连接推送。
func NotifyAll(ctx context.Context, bus EventBus, event string, payload interface{}) error {
	if bus == nil {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, "notify: nil event bus")
	}
	if event == "" {
		return pkg.NewAppError(pkg.INVALID_PARAMS, "notify: empty event")
	}
	if _, isBytes := payload.([]byte); isBytes {
		return pkg.NewAppError(pkg.INTERNAL_ERROR, "notify: payload must not be []byte")
	}
	if err := bus.PublishNamespace(ctx, event, payload); err != nil {
		return fmt.Errorf("notify all: %w", err)
	}
	return nil
}
