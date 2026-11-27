package signal

import (
	"sync"
	"testing"
	"time"

	"GOSpeak/internal/ws"
)

// 建房密码哈希必须在 h.mu 之外执行：bcrypt.DefaultCost 约 60–100ms，
// 持全局写锁跑哈希会阻塞整机信令（旧实现在 h.mu 锁内调用 pkg.HashPassword）。
// 这里用阻塞式哈希器确定性验证「哈希进行中全局写锁可获取」。
func TestOnRoomCreate_HashesPasswordOutsideHubLock(t *testing.T) {
	h := newTestHub()

	hashStarted := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	h.hashPwd = func(string) (string, error) {
		once.Do(func() { close(hashStarted) })
		<-release
		return "$2a$10$fakehash", nil
	}

	conn := newAuthedMockClient("socket-hash", "user-hash")
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.OnRoomCreate(conn, `{"room":"lock-free-room","password":"secret"}`)
	}()

	select {
	case <-hashStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("password hashing never started")
	}

	// 哈希进行中：全局写锁必须可获取。旧实现持锁跑 bcrypt，这里会超时。
	lockFree := make(chan struct{})
	go func() {
		h.mu.Lock()
		h.mu.Unlock()
		close(lockFree)
	}()
	select {
	case <-lockFree:
	case <-time.After(2 * time.Second):
		t.Fatal("h.mu is held while password hashing: bcrypt still runs under the global lock")
	}

	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("OnRoomCreate did not finish")
	}

	h.mu.RLock()
	room := h.rooms["lock-free-room"]
	h.mu.RUnlock()
	if room == nil {
		t.Fatal("expected room to be created")
	}
	if room.Password != "$2a$10$fakehash" {
		t.Fatalf("room password = %q, want the hashed value", room.Password)
	}
	if !conn.hasEvent(EventRoomCreated) {
		t.Fatal("expected room:created event")
	}
}

// 建房并发安全：哈希在锁外进行，锁内必须复查存在性，避免重复建房覆盖成员表。
func TestOnRoomCreate_ConcurrentCreateKeepsSingleRoom(t *testing.T) {
	h := newTestHub()
	// 用真实 Fanout（线程安全）替代 mockBroadcaster：并发建房会并发 Join。
	h.fanout = ws.NewFanout()
	h.hashPwd = func(string) (string, error) { return "$2a$10$fakehash", nil }

	const n = 8
	var wg sync.WaitGroup
	conns := make([]*mockClient, 0, n)
	for i := 0; i < n; i++ {
		c := newAuthedMockClient("socket-concurrent-"+string(rune('a'+i)), "user")
		conns = append(conns, c)
	}
	wg.Add(n)
	for _, c := range conns {
		go func(c *mockClient) {
			defer wg.Done()
			h.OnRoomCreate(c, `{"room":"race-create","password":"secret"}`)
		}(c)
	}
	wg.Wait()

	h.mu.RLock()
	room := h.rooms["race-create"]
	h.mu.RUnlock()
	if room == nil {
		t.Fatal("expected room to exist")
	}
	created := 0
	for _, c := range conns {
		if c.hasEvent(EventRoomCreated) {
			created++
		}
	}
	if created != n {
		t.Fatalf("every create attempt must answer, got %d/%d acks", created, n)
	}
}
