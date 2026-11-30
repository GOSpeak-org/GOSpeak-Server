package protocol

import (
	"encoding/json"
	"testing"
)

// ACK 结果 struct 的 JSON 必须与 signal/ws 现有 wire 逐字节一致：
// 本次只补类型描述，不允许改变线上报文（字段名、顺序、omitempty 语义）。
// want 取自 signal 层各 handler 现有返回（OnRoomJoin / OnRoomJoinSFU /
// 各失败分支的 map 字面量）以及 ws.ACKError。
func TestAckResultStructsMatchWireJSON(t *testing.T) {
	cases := []struct {
		name string
		v    interface{}
		want string
	}{
		{
			"room:join success",
			RoomJoinAck{Room: "lobby", Identity: "alice"},
			`{"room":"lobby","identity":"alice"}`,
		},
		{
			"room:join:sfu success",
			RoomJoinSFUAck{OK: true, Room: "lobby", Identity: "alice", Members: []MemberInfo{{ID: "s1", Identity: "alice"}}},
			`{"ok":true,"room":"lobby","identity":"alice","members":[{"id":"s1","identity":"alice","name":"","display_name":"","avatar":"","is_muted":false,"is_mic_muted":false,"joined_at":0}]}`,
		},
		{
			"room data-level error",
			RoomAckError{Error: "wrong room password"},
			`{"error":"wrong room password"}`,
		},
		{
			"room data-level error with mute context",
			RoomAckError{Error: "user is muted", Muted: true, Permanent: true, Remaining: 12},
			`{"error":"user is muted","muted":true,"permanent":true,"remaining":12}`,
		},
		{
			"room data-level error with limit context",
			RoomAckError{Error: "room is full", Limit: 8, Count: 8},
			`{"error":"room is full","limit":8,"count":8}`,
		},
		{
			"envelope error",
			AckError{Code: 2001, Message: "room is required"},
			`{"code":2001,"message":"room is required"}`,
		},
	}
	for _, tc := range cases {
		got, err := json.Marshal(tc.v)
		if err != nil {
			t.Fatalf("%s: marshal: %v", tc.name, err)
		}
		if string(got) != tc.want {
			t.Errorf("%s: wire JSON drifted\n got: %s\nwant: %s", tc.name, got, tc.want)
		}
	}
}

// room:leave 的成功 ACK data 在 wire 上是裸房间名字符串（marshalAck(req.Room)），
// 因此 Catalog 用基础类型 "string" 描述，而不是 payload struct。
func TestRoomLeaveAckDataIsBareString(t *testing.T) {
	var leave Event
	found := false
	for _, e := range Catalog {
		if e.Name == EventRoomLeave {
			leave = e
			found = true
		}
	}
	if !found {
		t.Fatalf("catalog missing %s", EventRoomLeave)
	}
	if leave.AckData != "string" || !IsAckBaseType(leave.AckData) {
		t.Fatalf("%s AckData = %q, want base type \"string\"", EventRoomLeave, leave.AckData)
	}
	data, err := json.Marshal("lobby")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `"lobby"` {
		t.Fatalf("bare room name wire = %s", data)
	}
}
