package bus

import (
	"context"
	"testing"
	"time"
)

func TestRuntime_SetRemoteHookReceivesPeerEvents(t *testing.T) {
	rt, err := Init(InitConfig{Prefix: "gospeak", Deliverer: nopDeliverer{}})
	if err != nil {
		t.Fatalf("init runtime: %v", err)
	}
	defer func() {
		if err := rt.Close(); err != nil {
			t.Fatalf("close runtime: %v", err)
		}
	}()

	got := make(chan string, 1)
	rt.SetRemoteHook(func(event string, _ interface{}) {
		got <- event
	})

	peer, err := NewNATSBus(NATSBusConfig{
		URL:           rt.embedded.ClientURL(),
		SubjectPrefix: "gospeak",
		InstanceID:    "peer-instance",
		Deliverer:     nopDeliverer{},
	})
	if err != nil {
		t.Fatalf("new peer bus: %v", err)
	}
	defer func() {
		if err := peer.Close(); err != nil {
			t.Fatalf("close peer bus: %v", err)
		}
	}()

	if err := peer.PublishNamespace(context.Background(), "sfu.provider-changed", map[string]interface{}{"provider": "livekit"}); err != nil {
		t.Fatalf("publish peer event: %v", err)
	}

	select {
	case event := <-got:
		if event != "sfu.provider-changed" {
			t.Fatalf("remote hook event = %q, want sfu.provider-changed", event)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for remote hook on peer event")
	}
}

func TestRuntime_CloseDisconnectsBus(t *testing.T) {
	rt, err := Init(InitConfig{Prefix: "gospeak", Deliverer: nopDeliverer{}})
	if err != nil {
		t.Fatalf("init runtime: %v", err)
	}
	if err := rt.Close(); err != nil {
		t.Fatalf("close runtime: %v", err)
	}
	if rt.Bus.IsConnected() {
		t.Fatal("bus still connected after runtime close")
	}
	if err := rt.Close(); err != nil {
		t.Fatalf("second close should be idempotent: %v", err)
	}
}
