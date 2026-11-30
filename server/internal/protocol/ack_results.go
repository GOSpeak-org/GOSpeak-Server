package protocol

// ACK 结果结构（上行请求的应答，wire 上对应 ws.ACK）。
//
// 服务端历史上有两条失败通道，本次只补齐类型描述、不改线上报文：
//   - 帧级 error 通道：ws.ACK.error = {code, message}，message 族与 private:send 使用；
//   - data 级 error 通道：ws.ACK.data.error = "message"（无错误码），room 族使用。
//
// 成功 ACK 的 data 由 handler 返回的 JSON 文本承载（ws.ACK.Data 是 string），
// 客户端 emitAck 解析后得到下列结构；genprotocol 据此生成 AckResultMap。

// AckError 是帧级失败载荷（ws.ACK.Error）。
type AckError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// RoomAckError 是 room 族 ACK 的 data 级失败载荷：业务错误写进 data.error。
// 其余字段是按失败原因附带的上下文（房间/身份/禁言剩余秒数/人数上限等），
// 与 signal 层各失败分支返回的字段逐字一致；未携带的字段由 omitempty 省略。
type RoomAckError struct {
	Error     string `json:"error"`
	Room      string `json:"room,omitempty"`
	Identity  string `json:"identity,omitempty"`
	Muted     bool   `json:"muted,omitempty"`
	Permanent bool   `json:"permanent,omitempty"`
	Remaining int64  `json:"remaining,omitempty"`
	Limit     uint   `json:"limit,omitempty"`
	Count     int    `json:"count,omitempty"`
}

// RoomJoinAck 是 room:join 成功 ACK 的 data。
type RoomJoinAck struct {
	Room     string `json:"room"`
	Identity string `json:"identity"`
}

// RoomJoinSFUAck 是 room:join:sfu 成功 ACK 的 data。
type RoomJoinSFUAck struct {
	OK       bool         `json:"ok"`
	Room     string       `json:"room"`
	Identity string       `json:"identity"`
	Members  []MemberInfo `json:"members"`
}
