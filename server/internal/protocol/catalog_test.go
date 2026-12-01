package protocol

import "testing"

func TestCatalogIntegrity(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range Catalog {
		if e.Name == "" {
			t.Fatal("catalog entry with empty Name")
		}
		if seen[e.Name] {
			t.Fatalf("duplicate event name: %s", e.Name)
		}
		seen[e.Name] = true
		switch e.Dir {
		case DirClientToServer, DirServerToClient, DirBoth, DirInternal:
		default:
			t.Fatalf("event %s: invalid dir %q", e.Name, e.Dir)
		}
		if e.Payload != "" && !payloadStructs[e.Payload] {
			t.Fatalf("event %s: payload %q not defined in package", e.Name, e.Payload)
		}
	}
	// 事件名必须等于常量值（防 Catalog 手抄漂移）
	for _, e := range Catalog {
		if v, ok := eventConsts[e.Name]; ok && v != e.Name {
			t.Fatalf("event %s: constant value mismatch %q", e.Name, v)
		}
	}
	// 每个 Catalog 事件必须登记在 eventConsts（防漏登记）
	for _, e := range Catalog {
		if _, ok := eventConsts[e.Name]; !ok {
			t.Fatalf("event %s: not registered in eventConsts", e.Name)
		}
	}
}

// ACK 结果两态必须完整：Ack=true ⇒ 声明失败载荷与通道；Ack=false ⇒ 不得声明。
// 失败通道与载荷类型必须匹配：data 通道用 RoomAckError，error 通道用 AckError。
func TestCatalogAckResults(t *testing.T) {
	ackEvents := 0
	for _, e := range Catalog {
		if !e.Ack {
			if e.AckData != "" || e.AckError != "" || e.AckErrorIn != "" {
				t.Fatalf("event %s: ack result declared but Ack=false", e.Name)
			}
			continue
		}
		ackEvents++
		if e.AckError == "" || e.AckErrorIn == "" {
			t.Fatalf("event %s: Ack=true must declare AckError and AckErrorIn", e.Name)
		}
		if e.AckErrorIn != AckErrorInEnvelope && e.AckErrorIn != AckErrorInData {
			t.Fatalf("event %s: invalid AckErrorIn %q", e.Name, e.AckErrorIn)
		}
		if !payloadStructs[e.AckError] {
			t.Fatalf("event %s: AckError %q not defined in package", e.Name, e.AckError)
		}
		if e.AckData != "" && !payloadStructs[e.AckData] && !ackBaseTypes[e.AckData] {
			t.Fatalf("event %s: AckData %q is neither a payload struct nor a base type", e.Name, e.AckData)
		}
		switch e.AckErrorIn {
		case AckErrorInData:
			if e.AckError != "RoomAckError" {
				t.Fatalf("event %s: data 通道的失败载荷必须是 RoomAckError，got %q", e.Name, e.AckError)
			}
		case AckErrorInEnvelope:
			if e.AckError != "AckError" {
				t.Fatalf("event %s: error 通道的失败载荷必须是 AckError，got %q", e.Name, e.AckError)
			}
		}
	}
	if ackEvents == 0 {
		t.Fatal("expected Catalog to contain ack events")
	}
}

// catalogEntry 按事件名查 Catalog 条目。
func catalogEntry(name string) (Event, bool) {
	for _, e := range Catalog {
		if e.Name == name {
			return e, true
		}
	}
	return Event{}, false
}

// message:send 的 ACK 语义边界必须被目录钉死：
//   - Ack=true：上行必须有 ACK，否则客户端拿不到「已受理/被拒」的结果；
//   - AckData==""：成功 ACK 不带任何业务 data，只表示「服务端已受理」。
//
// 消息落库事实**只能**由 message:created 表达，客户端不得以 ACK 成功作为
// 已送达依据。若本测试失败（AckData 非空或 Ack=false），说明目录条目与设计
// 冲突，必须先修正 Catalog 再改其他代码。
func TestMessageSendAckSemanticsDocumented(t *testing.T) {
	entry, ok := catalogEntry(EventMessageSend)
	if !ok {
		t.Fatalf("message:send missing from catalog")
	}
	if !entry.Ack {
		t.Fatalf("message:send must require ACK")
	}
	if entry.AckData != "" {
		t.Fatalf("message:send ACK must carry no data, got %q", entry.AckData)
	}
}

// 关键事件的 ACK 结果必须被 Catalog 覆盖（防漏登记导致生成侧退回 unknown）。
func TestCatalogAckResultCoverage(t *testing.T) {
	want := map[string]Event{
		EventRoomJoin:       {AckData: "RoomJoinAck", AckError: "RoomAckError", AckErrorIn: AckErrorInData},
		EventRoomJoinSFU:    {AckData: "RoomJoinSFUAck", AckError: "RoomAckError", AckErrorIn: AckErrorInData},
		EventRoomLeave:      {AckData: "string", AckError: "RoomAckError", AckErrorIn: AckErrorInData},
		EventMessageSend:    {AckError: "AckError", AckErrorIn: AckErrorInEnvelope},
		EventMessageEdit:    {AckError: "AckError", AckErrorIn: AckErrorInEnvelope},
		EventMessageDelete:  {AckError: "AckError", AckErrorIn: AckErrorInEnvelope},
		EventMessageReact:   {AckError: "AckError", AckErrorIn: AckErrorInEnvelope},
		EventMessageUnreact: {AckError: "AckError", AckErrorIn: AckErrorInEnvelope},
		EventPrivateSend:    {AckData: "MessageDTO", AckError: "AckError", AckErrorIn: AckErrorInEnvelope},
	}
	byName := map[string]Event{}
	for _, e := range Catalog {
		byName[e.Name] = e
	}
	for name, exp := range want {
		got, ok := byName[name]
		if !ok {
			t.Fatalf("catalog missing ack event %s", name)
		}
		if !got.Ack {
			t.Fatalf("event %s: Ack must be true", name)
		}
		if got.AckData != exp.AckData || got.AckError != exp.AckError || got.AckErrorIn != exp.AckErrorIn {
			t.Fatalf("event %s: ack result = {%q,%q,%q}, want {%q,%q,%q}", name,
				got.AckData, got.AckError, got.AckErrorIn, exp.AckData, exp.AckError, exp.AckErrorIn)
		}
	}
}
