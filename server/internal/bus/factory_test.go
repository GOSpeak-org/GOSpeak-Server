package bus

import (
	"testing"
)

type nopDeliverer struct{}

func (nopDeliverer) BroadcastToNamespace(string, interface{})    {}
func (nopDeliverer) BroadcastToRoom(string, string, interface{}) {}

func TestInit_StartsEmbedded(t *testing.T) {
	rt, err := Init(InitConfig{
		Prefix:    "gospeak",
		Deliverer: nopDeliverer{},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rt.Close(); err != nil {
			t.Fatalf("close runtime: %v", err)
		}
	}()
	b := rt.Bus
	if b.Mode() != "embedded" {
		t.Fatalf("mode = %q, want embedded", b.Mode())
	}
	if !b.IsConnected() {
		t.Fatal("expected connected")
	}
	if b.InstanceID() == "" {
		t.Fatal("empty instance id")
	}
	if rt.Conn == nil {
		t.Fatal("nil runtime connection")
	}
	if rt.MembershipStore == nil {
		t.Fatal("nil membership store")
	}
	if rt.AuthStore == nil {
		t.Fatal("nil auth store")
	}
	if rt.JobQueue == nil {
		t.Fatal("nil job queue")
	}
	if got := rt.MembershipStore.Backend(); got != "nats" {
		t.Fatalf("membership backend = %q, want nats", got)
	}
	if got := rt.AuthStore.Backend(); got != "nats" {
		t.Fatalf("auth store backend = %q, want nats", got)
	}
}

func TestRuntime_CloseIsIdempotent(t *testing.T) {
	storeDir := t.TempDir()
	rt, err := Init(InitConfig{
		Prefix:    "gospeak",
		Deliverer: nopDeliverer{},
		StoreDir:  storeDir + "/nats",
	})
	if err != nil {
		t.Fatal(err)
	}
	rt.SetRemoteHook(func(string, interface{}) {})
	if err := rt.Close(); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := rt.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
	if err := rt.Bus.Close(); err != nil {
		t.Fatalf("bus close after runtime close: %v", err)
	}
}

func TestRuntime_CloseNilSafe(t *testing.T) {
	var rt *Runtime
	if err := rt.Close(); err != nil {
		t.Fatalf("nil runtime close: %v", err)
	}
	rt.SetRemoteHook(func(string, interface{}) {})
}
