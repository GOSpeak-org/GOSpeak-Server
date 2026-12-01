// Package protocol 是 WS 事件协议的单一事实源：事件名、方向、ACK 需求、
// payload struct 全部在此定义。前端 TS 产物由 cmd/gen-protocol 从本包生成，
// 禁止在任何其他包手工书写 wire 事件名字符串。
package protocol

type Direction string

const (
	DirClientToServer Direction = "c2s"
	DirServerToClient Direction = "s2c"
	DirBoth           Direction = "both"
	DirInternal       Direction = "internal"
)

const (
	EventConnect    = "connection"
	EventDisconnect = "disconnect"

	EventRoomCreate  = "room:create"
	EventRoomJoin    = "room:join"
	EventRoomLeave   = "room:leave"
	EventRoomList    = "room:list"
	EventRoomJoinSFU = "room:join:sfu"

	EventRoomCreated    = "room:created"
	EventRoomLeft       = "room:left"
	EventRoomUpdated    = "room:updated"
	EventMemberJoined   = "member:joined"
	EventMemberLeft     = "member:left"
	EventMemberUpdated  = "member:updated"
	EventRoomListResult = "room:list:result"

	EventMemberMicState = "member:mic-state"
	EventRoomKick       = "room:kick"
	EventRoomKicked     = "room:kicked"

	EventMemberSpeaking     = "member:speaking"
	EventRoomActiveSpeakers = "room:active-speakers"

	// 文字房「正在输入」：客户端上报 typing，服务端按房间广播（含上报者
	// identity，前端自行过滤自己）。不落库、不保证送达，纯 UI 提示。
	EventTyping = "typing"

	EventUserMuted   = "user:muted"
	EventUserUnmuted = "user:unmuted"

	// 成员级禁言事件（订阅端静音用）：所有客户端按 identity 静音/恢复远端 track。
	EventMemberMuted   = "member:muted"
	EventMemberUnmuted = "member:unmuted"

	EventSFUProviderChanged = "sfu:provider-changed"

	// message:send 是上行发消息请求。成功 ACK 的 data 为空（Catalog 里
	// AckData = ""），只表示「服务端已受理」：鉴权、限流与入队通过而已，
	// 既不代表消息已落库，也不代表已送达其他端。
	// 消息落库这一事实**只能**由 message:created 表达；客户端必须以
	// message:created（或按 client_nonce 补拉）确认落库，不得以 ACK 成功
	// 作为「已送达」依据。
	EventMessageSend    = "message:send"
	EventMessageEdit    = "message:edit"
	EventMessageDelete  = "message:delete"
	EventMessageReact   = "message:react"
	EventMessageUnreact = "message:unreact"

	EventMessageCreated  = "message:created"
	EventMessageUpdated  = "message:updated"
	EventMessageDeleted  = "message:deleted"
	EventMessageReaction = "message:reaction"

	EventPrivateSend = "private:send"
	EventPrivateNew  = "private:new"

	// 系统公告（服务端推送）：平台公告走 namespace 广播，域公告定向投递到 __user 房间。
	EventAnnouncementNew = "announcement:new"
)

const (
	// AckErrorInEnvelope 失败走帧级 ACK.error（{code, message}）。
	AckErrorInEnvelope = "error"
	// AckErrorInData 失败走 ACK.data.error（room 族历史约定，仅错误消息、无错误码）。
	AckErrorInData = "data"
)

// Event 是目录中的一个事件条目。
type Event struct {
	Name    string    // wire 事件名
	Dir     Direction // 方向；DirInternal 不产出前端 TS
	Ack     bool      // 上行是否需要 ACK（仅 c2s/both 有意义）
	Payload string    // payloads.go 中的 struct 名；"" 表示该事件无业务字段（内部连接事件等）

	// 以下三项描述 ACK 结果的两态，仅 Ack=true 的事件声明（genprotocol 生成
	// TS 的 AckResultMap；catalog_test 校验三者的完整性）。

	// AckData 成功 ACK 的 data 类型：ack_results.go 中的 struct 名、
	// ackBaseTypes 里的基础类型，或 ""（成功 ACK 无业务 data）。
	AckData string
	// AckError 失败 ACK 的载荷 struct 名：AckError（帧级）或 RoomAckError（data 级）。
	AckError string
	// AckErrorIn 失败载荷所在通道：AckErrorInEnvelope / AckErrorInData。
	AckErrorIn string
}

// ackBaseTypes 是 AckData 允许直接引用的基础类型（wire 上是裸标量）。
// 当前只有 room:leave：成功 ACK 的 data 是房间名字符串。
var ackBaseTypes = map[string]bool{
	"string": true,
}

// IsAckBaseType 判断名字是否为 AckData 允许的基础类型（genprotocol 共用同一集合）。
func IsAckBaseType(name string) bool {
	return ackBaseTypes[name]
}

// payloadStructs 供测试校验 Payload / AckData / AckError 引用；
// 每新增 payload struct（含 ACK 结果 struct）同步登记。
var payloadStructs = map[string]bool{
	"RoomJoinAck":    true,
	"RoomJoinSFUAck": true,
	"AckError":       true,
	"RoomAckError":   true,

	"RoomRequest":           true,
	"RoomListRequest":       true,
	"RoomKickRequest":       true,
	"MemberMicStatePayload": true,
	"MemberSpeakingPayload": true,
	"MemberInfo":            true,
	"RoomInfo":              true,
	"MuteInfo":              true,

	"PermissionsInvalidatedPayload":  true,
	"MuteChangedPayload":             true,
	"MuteExpiredPayload":             true,
	"DomainMembershipChangedPayload": true,
	"DomainMemberAddedPayload":       true,
	"RoomListChangedPayload":         true,
	"DomainPolicyChangedPayload":     true,
	"StateRoomChangedPayload":        true,

	"MemberLeftPayload":         true,
	"MemberUpdatedPayload":      true,
	"RoomActiveSpeakersPayload": true,
	"TypingPayload":             true,
	"RoomListResultPayload":     true,
	"RoomListLayoutPayload":     true,
	"RoomListGroupPayload":      true,
	"RoomKickedPayload":         true,
	"RoomLeftPayload":           true,
	"MemberMutedStatePayload":   true,
	"SFUProviderChangedPayload": true,

	"MessageDTO":             true,
	"MessageReactionPayload": true,
	"MessageSendPayload":     true,
	"MessageMutatePayload":   true,
	"PrivateSendPayload":     true,
	"AnnouncementPayload":    true,
}

// eventConsts 供测试校验 Catalog 与常量一致；登记全部事件名常量。
var eventConsts = map[string]string{
	EventConnect:    EventConnect,
	EventDisconnect: EventDisconnect,

	EventRoomCreate:  EventRoomCreate,
	EventRoomJoin:    EventRoomJoin,
	EventRoomLeave:   EventRoomLeave,
	EventRoomList:    EventRoomList,
	EventRoomJoinSFU: EventRoomJoinSFU,

	EventRoomCreated:    EventRoomCreated,
	EventRoomLeft:       EventRoomLeft,
	EventRoomUpdated:    EventRoomUpdated,
	EventMemberJoined:   EventMemberJoined,
	EventMemberLeft:     EventMemberLeft,
	EventMemberUpdated:  EventMemberUpdated,
	EventRoomListResult: EventRoomListResult,

	EventMemberMicState: EventMemberMicState,
	EventRoomKick:       EventRoomKick,
	EventRoomKicked:     EventRoomKicked,

	EventMemberSpeaking:     EventMemberSpeaking,
	EventRoomActiveSpeakers: EventRoomActiveSpeakers,
	EventTyping:             EventTyping,

	EventUserMuted:     EventUserMuted,
	EventUserUnmuted:   EventUserUnmuted,
	EventMemberMuted:   EventMemberMuted,
	EventMemberUnmuted: EventMemberUnmuted,

	EventSFUProviderChanged: EventSFUProviderChanged,

	EventMessageSend:    EventMessageSend,
	EventMessageEdit:    EventMessageEdit,
	EventMessageDelete:  EventMessageDelete,
	EventMessageReact:   EventMessageReact,
	EventMessageUnreact: EventMessageUnreact,

	EventMessageCreated:  EventMessageCreated,
	EventMessageUpdated:  EventMessageUpdated,
	EventMessageDeleted:  EventMessageDeleted,
	EventMessageReaction: EventMessageReaction,

	EventPrivateSend: EventPrivateSend,
	EventPrivateNew:  EventPrivateNew,

	EventAnnouncementNew: EventAnnouncementNew,

	EventPermissionsInvalidated:  EventPermissionsInvalidated,
	EventMuteChanged:             EventMuteChanged,
	EventDomainMembershipChanged: EventDomainMembershipChanged,
	EventMuteExpired:             EventMuteExpired,
	EventDomainMemberAdded:       EventDomainMemberAdded,
	EventRoomListChanged:         EventRoomListChanged,
	EventDomainPolicyChanged:     EventDomainPolicyChanged,
	EventStateRoomChanged:        EventStateRoomChanged,
}

// Catalog 是全部事件的权威目录。Ack 标志与 signal/hub.go SetupFanout 的
// Handle/HandleAck 注册一一对应；Payload 指向该事件在 wire 上的实际结构，
// c2s 条目只登记 signal 层真正反序列化读取的字段。
var Catalog = []Event{
	{Name: EventConnect, Dir: DirInternal},
	{Name: EventDisconnect, Dir: DirInternal},

	{Name: EventRoomCreate, Dir: DirClientToServer, Payload: "RoomRequest"},
	{Name: EventRoomJoin, Dir: DirClientToServer, Ack: true, Payload: "RoomRequest",
		AckData: "RoomJoinAck", AckError: "RoomAckError", AckErrorIn: AckErrorInData},
	{Name: EventRoomLeave, Dir: DirClientToServer, Ack: true, Payload: "RoomRequest",
		AckData: "string", AckError: "RoomAckError", AckErrorIn: AckErrorInData},
	{Name: EventRoomList, Dir: DirClientToServer, Payload: "RoomListRequest"},
	{Name: EventRoomJoinSFU, Dir: DirClientToServer, Ack: true, Payload: "RoomRequest",
		AckData: "RoomJoinSFUAck", AckError: "RoomAckError", AckErrorIn: AckErrorInData},

	{Name: EventRoomCreated, Dir: DirServerToClient},
	{Name: EventRoomLeft, Dir: DirServerToClient, Payload: "RoomLeftPayload"},
	{Name: EventRoomUpdated, Dir: DirServerToClient, Payload: "RoomInfo"},
	{Name: EventMemberJoined, Dir: DirServerToClient, Payload: "MemberInfo"},
	{Name: EventMemberLeft, Dir: DirServerToClient, Payload: "MemberLeftPayload"},
	{Name: EventMemberUpdated, Dir: DirServerToClient, Payload: "MemberUpdatedPayload"},
	{Name: EventRoomListResult, Dir: DirServerToClient, Payload: "RoomListResultPayload"},

	{Name: EventMemberMicState, Dir: DirClientToServer, Payload: "MemberMicStatePayload"},
	{Name: EventRoomKick, Dir: DirClientToServer, Payload: "RoomKickRequest"},
	{Name: EventRoomKicked, Dir: DirServerToClient, Payload: "RoomKickedPayload"},

	{Name: EventMemberSpeaking, Dir: DirClientToServer, Payload: "MemberSpeakingPayload"},
	{Name: EventRoomActiveSpeakers, Dir: DirServerToClient, Payload: "RoomActiveSpeakersPayload"},
	{Name: EventTyping, Dir: DirBoth, Payload: "TypingPayload"},

	{Name: EventUserMuted, Dir: DirServerToClient, Payload: "MuteInfo"},
	{Name: EventUserUnmuted, Dir: DirServerToClient, Payload: "MuteInfo"},
	{Name: EventMemberMuted, Dir: DirServerToClient, Payload: "MemberMutedStatePayload"},
	{Name: EventMemberUnmuted, Dir: DirServerToClient, Payload: "MemberMutedStatePayload"},

	{Name: EventSFUProviderChanged, Dir: DirServerToClient, Payload: "SFUProviderChangedPayload"},

	// message:send：Ack=true 且 AckData="" —— 成功 ACK 不带任何业务 data，
	// 语义边界为「服务端已受理」。落库事实由下面的 message:created 表达
	// （DirServerToClient + MessageDTO，含 client_nonce 供发送端对账）；
	// 客户端不得把 ACK 成功当作已送达。
	{Name: EventMessageSend, Dir: DirClientToServer, Ack: true, Payload: "MessageSendPayload",
		AckError: "AckError", AckErrorIn: AckErrorInEnvelope},
	{Name: EventMessageEdit, Dir: DirClientToServer, Ack: true, Payload: "MessageMutatePayload",
		AckError: "AckError", AckErrorIn: AckErrorInEnvelope},
	{Name: EventMessageDelete, Dir: DirClientToServer, Ack: true, Payload: "MessageMutatePayload",
		AckError: "AckError", AckErrorIn: AckErrorInEnvelope},
	{Name: EventMessageReact, Dir: DirClientToServer, Ack: true, Payload: "MessageMutatePayload",
		AckError: "AckError", AckErrorIn: AckErrorInEnvelope},
	{Name: EventMessageUnreact, Dir: DirClientToServer, Ack: true, Payload: "MessageMutatePayload",
		AckError: "AckError", AckErrorIn: AckErrorInEnvelope},
	// message:created 是消息落库的唯一事实来源（服务端落库后广播），
	// 携带完整 MessageDTO（含 client_nonce，供发送端把乐观气泡换成真实消息）。
	// 与 message:send 的 ACK 语义互不替代：ACK 只表示已受理。
	{Name: EventMessageCreated, Dir: DirServerToClient, Payload: "MessageDTO"},
	{Name: EventMessageUpdated, Dir: DirServerToClient, Payload: "MessageDTO"},
	{Name: EventMessageDeleted, Dir: DirServerToClient, Payload: "MessageDTO"},
	{Name: EventMessageReaction, Dir: DirServerToClient, Payload: "MessageReactionPayload"},

	{Name: EventPrivateSend, Dir: DirClientToServer, Ack: true, Payload: "PrivateSendPayload",
		AckData: "MessageDTO", AckError: "AckError", AckErrorIn: AckErrorInEnvelope},
	{Name: EventPrivateNew, Dir: DirServerToClient, Payload: "MessageDTO"},

	{Name: EventAnnouncementNew, Dir: DirServerToClient, Payload: "AnnouncementPayload"},

	// bus 内部事件（Go→Go，不产出 TS）
	{Name: EventPermissionsInvalidated, Dir: DirInternal, Payload: "PermissionsInvalidatedPayload"},
	{Name: EventMuteChanged, Dir: DirInternal, Payload: "MuteChangedPayload"},
	{Name: EventDomainMembershipChanged, Dir: DirInternal, Payload: "DomainMembershipChangedPayload"},
	{Name: EventMuteExpired, Dir: DirInternal, Payload: "MuteExpiredPayload"},
	{Name: EventDomainMemberAdded, Dir: DirInternal, Payload: "DomainMemberAddedPayload"},
	{Name: EventRoomListChanged, Dir: DirInternal, Payload: "RoomListChangedPayload"},
	{Name: EventDomainPolicyChanged, Dir: DirInternal, Payload: "DomainPolicyChangedPayload"},
	{Name: EventStateRoomChanged, Dir: DirInternal, Payload: "StateRoomChangedPayload"},
}
