package genprotocol

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"GOSpeak/internal/protocol"
)

func TestGolden(t *testing.T) {
	pkgDir := filepath.Join("..", "protocol")
	files, err := Generate(pkgDir)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	for _, name := range []string{"events.ts", "payloads.ts", "envelope.ts"} {
		want, err := os.ReadFile(filepath.Join("testdata", "golden", name))
		if err != nil {
			t.Fatalf("read golden %s: %v", name, err)
		}
		if files[name] != string(want) {
			t.Errorf("%s drifted from golden; run go run ./cmd/gen-protocol -update-golden and commit", name)
		}
	}
}

func TestEventsHaveNoInternal(t *testing.T) {
	files, err := Generate(filepath.Join("..", "protocol"))
	if err != nil {
		t.Fatal(err)
	}
	events := files["events.ts"]
	internal := 0
	for _, ev := range protocol.Catalog {
		if ev.Dir != protocol.DirInternal {
			continue
		}
		internal++
		if strings.Contains(events, fmt.Sprintf(": %q", ev.Name)) {
			t.Errorf("internal event %q must not be declared in generated events.ts", ev.Name)
		}
	}
	if internal == 0 {
		t.Fatal("expected protocol.Catalog to contain DirInternal events")
	}
}

// ACK 结果必须由 Catalog 推导成具体类型：不能退回 unknown，且每个 Ack 事件
// 都要在 AckDataMap / AckFailureMap / ACK_ERROR_IN 三处登记。
func TestAckResultTypesAreConcrete(t *testing.T) {
	files, err := Generate(filepath.Join("..", "protocol"))
	if err != nil {
		t.Fatal(err)
	}
	envelope := files["envelope.ts"]
	if strings.Contains(envelope, "AckResult = AckPayload<unknown>") {
		t.Fatal("AckResult must not fall back to unknown")
	}
	for _, want := range []string{
		"export interface AckDataMap {",
		"export interface AckFailureMap {",
		"export const ACK_ERROR_IN = {",
		"export type AckResult<E extends AckEventName = AckEventName> = AckDataMap[E];",
	} {
		if !strings.Contains(envelope, want) {
			t.Fatalf("envelope.ts missing %q", want)
		}
	}
	ackEvents := 0
	for _, ev := range protocol.Catalog {
		if !ev.Ack {
			continue
		}
		ackEvents++
		dataType := ev.AckData
		if dataType == "" {
			dataType = "undefined"
		}
		if !strings.Contains(envelope, fmt.Sprintf("%q: %s;", ev.Name, dataType)) {
			t.Errorf("AckDataMap missing %s -> %s", ev.Name, dataType)
		}
		if !strings.Contains(envelope, fmt.Sprintf("%q: %s;", ev.Name, ev.AckError)) {
			t.Errorf("AckFailureMap missing %s -> %s", ev.Name, ev.AckError)
		}
		if !strings.Contains(envelope, fmt.Sprintf("%q: %q,", ev.Name, ev.AckErrorIn)) {
			t.Errorf("ACK_ERROR_IN missing %s -> %s", ev.Name, ev.AckErrorIn)
		}
	}
	if ackEvents == 0 {
		t.Fatal("expected ack events in protocol.Catalog")
	}
}

// ACK 结果引用的 struct 必须出现在 payloads.ts，并进入 envelope.ts 的 import，
// 否则 envelope.ts 会悬空引用、客户端编译失败。
func TestAckResultStructsEmittedInPayloads(t *testing.T) {
	files, err := Generate(filepath.Join("..", "protocol"))
	if err != nil {
		t.Fatal(err)
	}
	payloads := files["payloads.ts"]
	envelope := files["envelope.ts"]
	checked := 0
	for _, ev := range protocol.Catalog {
		if !ev.Ack {
			continue
		}
		for _, name := range []string{ev.AckData, ev.AckError} {
			if name == "" || protocol.IsAckBaseType(name) {
				continue
			}
			checked++
			if !strings.Contains(payloads, "export interface "+name+" {") {
				t.Errorf("payloads.ts missing ack struct %s", name)
			}
			if !strings.Contains(envelope, "\t"+name+",") {
				t.Errorf("envelope.ts import missing ack struct %s", name)
			}
		}
	}
	if checked == 0 {
		t.Fatal("expected ack result structs")
	}
}
