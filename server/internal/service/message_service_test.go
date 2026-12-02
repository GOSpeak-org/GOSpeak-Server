package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"GOSpeak/internal/bus"
	"GOSpeak/internal/model"
	"GOSpeak/internal/pkg"
	"GOSpeak/internal/protocol"
	"GOSpeak/internal/repository"

	"github.com/glebarez/sqlite"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ─── Fakes ───

type fakeBus struct {
	mu       sync.Mutex
	calls    []string      // event names recorded
	rooms    []string      // room keys recorded
	payloads []interface{} // payloads recorded
	err      error         // if set, PublishRoom returns this error
}

func (f *fakeBus) PublishRoom(_ context.Context, room, event string, payload interface{}) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.calls = append(f.calls, event)
	f.rooms = append(f.rooms, room)
	f.payloads = append(f.payloads, payload)
	return nil
}

func (f *fakeBus) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = nil
	f.rooms = nil
	f.payloads = nil
	f.err = nil
}

type fakeQueue struct {
	mu        sync.Mutex
	jobs      []bus.JobEnvelope
	err       error // if set, Publish returns this error
	onPublish func(bus.JobEnvelope) error
	hold      bool // true  simulates a worker that has not consumed queued jobs yet
	processed int
}

func (q *fakeQueue) Publish(_ context.Context, job bus.JobEnvelope) error {
	q.mu.Lock()
	if q.err != nil {
		err := q.err
		q.mu.Unlock()
		return err
	}
	q.jobs = append(q.jobs, job)
	hold := q.hold
	q.mu.Unlock()
	if !hold {
		// Default: emulate an inline worker so existing tests still observe
		// persisted rows after Send, while Send itself takes the queue path.
		_ = q.processNewJobs()
	}
	return nil
}

func (q *fakeQueue) processNewJobs() error {
	q.mu.Lock()
	if q.onPublish == nil || q.processed >= len(q.jobs) {
		q.mu.Unlock()
		return nil
	}
	jobs := append([]bus.JobEnvelope(nil), q.jobs[q.processed:]...)
	q.processed = len(q.jobs)
	callback := q.onPublish
	q.mu.Unlock()
	for _, job := range jobs {
		if err := callback(job); err != nil {
			return err
		}
	}
	return nil
}

func (q *fakeQueue) setHold(hold bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.hold = hold
}

func (q *fakeQueue) drain() error {
	q.setHold(false)
	return q.processNewJobs()
}

func (q *fakeQueue) reset() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.jobs = nil
	q.err = nil
	q.hold = false
	q.processed = 0
}

// testUserRepo records user lookup call counts for enrichAuthorInfo tests.
type testUserRepo struct {
	getByNameCalls  int
	getByNamesCalls int
	users           map[string]*model.User
}

func (r *testUserRepo) GetByName(name string) (*model.User, error) {
	r.getByNameCalls++
	user, ok := r.users[name]
	if !ok {
		return nil, gorm.ErrRecordNotFound
	}
	return user, nil
}

func (r *testUserRepo) GetByNames(names []string) (map[string]*model.User, error) {
	r.getByNamesCalls++
	users := make(map[string]*model.User, len(names))
	for _, name := range names {
		if user, ok := r.users[name]; ok {
			users[name] = user
		}
	}
	return users, nil
}

type userRepoCallCount struct {
	GetByName  int
	GetByNames int
}

func newTestMessageService(t *testing.T) *MessageService {
	t.Helper()
	svc := NewMessageService(nil, nil, nil, &testUserRepo{
		users: map[string]*model.User{
			"alice": {Name: "alice", DisplayName: "Alice"},
			"bob":   {Name: "bob", DisplayName: "Bob"},
		},
	})
	return svc
}

func testMessageRepoCallCount(t *testing.T, svc *MessageService) userRepoCallCount {
	t.Helper()
	repo, ok := svc.userRepo.(*testUserRepo)
	if !ok {
		t.Fatalf("expected *testUserRepo, got %T", svc.userRepo)
	}
	return userRepoCallCount{GetByName: repo.getByNameCalls, GetByNames: repo.getByNamesCalls}
}

// memRoomRepo is an in-memory room store implementing roomByUUID.

type allowAllDomainMembers struct{}

func (allowAllDomainMembers) IsMember(_, _ string) bool { return true }

type fakeDomainChecker struct {
	members map[string]bool
}

func (f fakeDomainChecker) IsMember(_, user string) bool {
	return f.members[user]
}

func testActor(identity string) MessageActor {
	return MessageActor{Identity: identity, UserUUID: identity}
}

func testActorWithUUID(identity, userUUID string) MessageActor {
	return MessageActor{Identity: identity, UserUUID: userUUID}
}

type memRoomRepo struct {
	mu    sync.Mutex
	rooms map[string]*model.Room
}

func (r *memRoomRepo) GetByUUID(uuid string) (*model.Room, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	room, ok := r.rooms[uuid]
	if !ok {
		return nil, gorm.ErrRecordNotFound
	}
	return room, nil
}

// newMemRoomRepo creates a memRoomRepo with pre-seeded text and voice rooms.
func newMemRoomRepo() *memRoomRepo {
	textUUID := uuid.New().String()
	voiceUUID := uuid.New().String()
	return &memRoomRepo{
		rooms: map[string]*model.Room{
			textUUID: {
				UUID: textUUID,
				Name: "test-text-room",
				Type: model.RoomTypeText,
			},
			voiceUUID: {
				UUID: voiceUUID,
				Name: "test-voice-room",
				Type: model.RoomTypeVoice,
			},
		},
	}
}

// addDomainTextRoom seeds a domain-scoped text room and returns its UUID.
func addDomainTextRoom(repo *memRoomRepo, name, domainUUID string) string {
	roomUUID := uuid.New().String()
	repo.mu.Lock()
	defer repo.mu.Unlock()
	repo.rooms[roomUUID] = &model.Room{
		UUID:       roomUUID,
		Name:       name,
		Type:       model.RoomTypeText,
		DomainUUID: domainUUID,
	}
	return roomUUID
}

// ─── Test Setup ───

// setupMessageServiceTest creates a MessageService with in-memory SQLite-backed
// MessageRepository and fake bus/queue. Returns the service, fakes, and the
// pre-seeded text room UUID.
func setupMessageServiceTest(t *testing.T) (*MessageService, *fakeBus, *fakeQueue, *memRoomRepo, string) {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open in-memory db: %v", err)
	}
	if err := db.AutoMigrate(&model.Message{}, &model.MessageReaction{}, &model.MessageMention{}); err != nil {
		t.Fatalf("failed to migrate: %v", err)
	}

	msgRepo := repository.NewMessageRepository(db)
	roomRepo := newMemRoomRepo()

	bus := &fakeBus{}
	queue := &fakeQueue{}

	svc := NewMessageService(msgRepo, roomRepo, allowAllDomainMembers{}, nil)
	// Do NOT set bus/queue by default — tests that need them wire them explicitly.
	// Default mode is sync-persist so chained operations (Send→Edit, Send→Delete)
	// find messages in DB.

	// Find the text room UUID
	var textUUID string
	for uuid, r := range roomRepo.rooms {
		if r.Type == model.RoomTypeText {
			textUUID = uuid
			break
		}
	}

	return svc, bus, queue, roomRepo, textUUID
}

// mustFindVoiceUUID returns the pre-seeded voice room UUID.
func mustFindVoiceUUID(r *memRoomRepo) string {
	for uuid, room := range r.rooms {
		if room.Type == model.RoomTypeVoice {
			return uuid
		}
	}
	return ""
}

func setupRestrictedMessageServiceTest(t *testing.T, members map[string]bool) (*MessageService, *gorm.DB, *memRoomRepo, string) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open in-memory db: %v", err)
	}
	if err := db.AutoMigrate(&model.Message{}, &model.MessageReaction{}, &model.MessageMention{}); err != nil {
		t.Fatalf("failed to migrate: %v", err)
	}
	msgRepo := repository.NewMessageRepository(db)
	roomRepo := newMemRoomRepo()
	svc := NewMessageService(msgRepo, roomRepo, fakeDomainChecker{members: members}, nil)
	var textUUID string
	for uuid, r := range roomRepo.rooms {
		if r.Type == model.RoomTypeText {
			textUUID = uuid
			break
		}
	}
	return svc, db, roomRepo, textUUID
}

// ─── Helpers ───

func assertNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func assertErrorCode(t *testing.T, err error, code pkg.ErrCode) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error with code %d, got nil", code)
	}
	var appErr *pkg.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected *pkg.AppError, got %T: %v", err, err)
	}
	if appErr.Code != code {
		t.Fatalf("expected error code %d, got %d: %s", code, appErr.Code, appErr.Message)
	}
}

// ─── Author Enrichment Tests ───

func TestEnrichAuthorInfo_Batch(t *testing.T) {
	svc := newTestMessageService(t)
	items := []MessageDTO{{AuthorID: "alice"}, {AuthorID: "bob"}, {AuthorID: "alice"}}
	svc.enrichAuthorInfo(items)
	if items[0].AuthorName == "" || items[1].AuthorName == "" {
		t.Fatal("expected author names enriched")
	}
	if calls := testMessageRepoCallCount(t, svc); calls.GetByName != 0 || calls.GetByNames != 1 {
		t.Fatalf("expected one batch call, got %+v", calls)
	}
}

// Live broadcast DTOs must carry author display info, otherwise clients render
// the raw username + letter avatar until the next history reload.
func TestMessageService_Send_BroadcastCarriesAuthorInfo(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })
	svc.userRepo = &testUserRepo{
		users: map[string]*model.User{
			"alice": {Name: "alice", DisplayName: "Alice", Avatar: "/uploads/alice.png"},
		},
	}
	svc.SetEventBus(bus)
	svc.SetJobQueue(queue)

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "hello", "", "", nil)
	assertNoError(t, err)
	if dto.AuthorName != "Alice" || dto.AuthorAvatar != "/uploads/alice.png" {
		t.Fatalf("expected returned dto enriched, got name=%q avatar=%q", dto.AuthorName, dto.AuthorAvatar)
	}

	if len(bus.payloads) != 1 {
		t.Fatalf("expected 1 broadcast payload, got %d", len(bus.payloads))
	}
	broadcast, ok := bus.payloads[0].(*MessageDTO)
	if !ok {
		t.Fatalf("expected *MessageDTO payload, got %T", bus.payloads[0])
	}
	if broadcast.AuthorName != "Alice" || broadcast.AuthorAvatar != "/uploads/alice.png" {
		t.Fatalf("expected broadcast author enriched, got name=%q avatar=%q", broadcast.AuthorName, broadcast.AuthorAvatar)
	}
}

func TestMessageService_Edit_BroadcastCarriesAuthorInfo(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })
	svc.userRepo = &testUserRepo{
		users: map[string]*model.User{
			"alice": {Name: "alice", DisplayName: "Alice", Avatar: "/uploads/alice.png"},
		},
	}

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "original", "", "", nil)
	assertNoError(t, err)

	svc.SetEventBus(bus)
	svc.SetJobQueue(queue)
	bus.reset()
	edited, err := svc.Edit(textUUID, dto.UUID, testActorWithUUID("alice", "uuid-alice"), "edited")
	assertNoError(t, err)
	if edited.AuthorName != "Alice" || edited.AuthorAvatar != "/uploads/alice.png" {
		t.Fatalf("expected edited dto enriched, got name=%q avatar=%q", edited.AuthorName, edited.AuthorAvatar)
	}

	if len(bus.payloads) != 1 {
		t.Fatalf("expected 1 broadcast payload, got %d", len(bus.payloads))
	}
	broadcast, ok := bus.payloads[0].(*MessageDTO)
	if !ok {
		t.Fatalf("expected *MessageDTO payload, got %T", bus.payloads[0])
	}
	if broadcast.AuthorName != "Alice" || broadcast.AuthorAvatar != "/uploads/alice.png" {
		t.Fatalf("expected broadcast author enriched, got name=%q avatar=%q", broadcast.AuthorName, broadcast.AuthorAvatar)
	}
}

// ─── Send Tests ───

func TestMessageService_RejectsNonDomainMemberForAllEndpoints(t *testing.T) {
	svc, db, roomRepo, textUUID := setupRestrictedMessageServiceTest(t, map[string]bool{"uuid-alice": true})
	room := roomRepo.rooms[textUUID]
	room.DomainUUID = "domain-a"

	if _, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "member message", "", "", nil); err != nil {
		t.Fatalf("member send should succeed: %v", err)
	}

	now := time.Now().UTC()
	msg := &model.Message{
		UUID:      uuid.New().String(),
		RoomUUID:  textUUID,
		AuthorID:  "eve",
		Content:   "owned by non-member",
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := db.Create(msg).Error; err != nil {
		t.Fatal(err)
	}

	_, sendErr := svc.Send(textUUID, testActorWithUUID("eve", "uuid-eve"), "hello", "", "", nil)
	assertErrorCode(t, sendErr, pkg.FORBIDDEN)
	_, editErr := svc.Edit(textUUID, msg.UUID, testActorWithUUID("eve", "uuid-eve"), "changed")
	assertErrorCode(t, editErr, pkg.FORBIDDEN)
	deleteErr := svc.Delete(textUUID, msg.UUID, testActorWithUUID("eve", "uuid-eve"), true)
	assertErrorCode(t, deleteErr, pkg.FORBIDDEN)
	reactErr := svc.React(textUUID, msg.UUID, testActorWithUUID("eve", "uuid-eve"), "+1")
	assertErrorCode(t, reactErr, pkg.FORBIDDEN)
	unreactErr := svc.Unreact(textUUID, msg.UUID, testActorWithUUID("eve", "uuid-eve"), "+1")
	assertErrorCode(t, unreactErr, pkg.FORBIDDEN)
	_, _, _, listErr := svc.ListHistory(textUUID, testActorWithUUID("eve", "uuid-eve"), "", 50, "")
	assertErrorCode(t, listErr, pkg.FORBIDDEN)
	_, searchErr := svc.Search(textUUID, testActorWithUUID("eve", "uuid-eve"), "owned", "")
	assertErrorCode(t, searchErr, pkg.FORBIDDEN)

	if _, _, _, err := svc.ListHistory(textUUID, testActorWithUUID("alice", "uuid-alice"), "", 50, ""); err != nil {
		t.Fatalf("member history should succeed: %v", err)
	}
}

func TestMessageService_UsesUserUUIDForDomainMembership(t *testing.T) {
	svc, _, roomRepo, textUUID := setupRestrictedMessageServiceTest(t, map[string]bool{"uuid-alice": true})
	room := roomRepo.rooms[textUUID]
	room.DomainUUID = "domain-a"

	if _, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "ok", "", "", nil); err != nil {
		t.Fatalf("member with matching user_uuid should succeed: %v", err)
	}
	_, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-eve"), "forbidden", "", "", nil)
	assertErrorCode(t, err, pkg.FORBIDDEN)
	_, err = svc.Send(textUUID, MessageActor{Identity: "alice"}, "missing uuid", "", "", nil)
	assertErrorCode(t, err, pkg.TOKEN_WRONG)
}

func TestMessageService_Send_Success(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })

	svc.SetEventBus(bus)
	svc.SetJobQueue(queue)

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Hello, world!", "", "", nil)
	assertNoError(t, err)

	if dto == nil {
		t.Fatal("expected non-nil DTO")
	}
	if dto.RoomUUID != textUUID {
		t.Errorf("expected room_uuid %s, got %s", textUUID, dto.RoomUUID)
	}
	if dto.AuthorID != "alice" {
		t.Errorf("expected author_id alice, got %s", dto.AuthorID)
	}
	if dto.AuthorUUID != "uuid-alice" {
		t.Errorf("expected author_uuid uuid-alice, got %s", dto.AuthorUUID)
	}
	if dto.Content != "Hello, world!" {
		t.Errorf("expected content 'Hello, world!', got %s", dto.Content)
	}
	if dto.Deleted {
		t.Error("expected deleted=false")
	}
	if dto.UUID == "" {
		t.Error("expected non-empty UUID")
	}
	if dto.CreatedAt.IsZero() {
		t.Error("expected non-zero CreatedAt")
	}

	// Bus should have received protocol.EventMessageCreated
	bus.mu.Lock()
	busCalls := len(bus.calls)
	bus.mu.Unlock()
	if busCalls != 1 {
		t.Errorf("expected 1 bus call, got %d", busCalls)
	}
	if len(bus.calls) > 0 && bus.calls[0] != protocol.EventMessageCreated {
		t.Errorf("expected bus event 'message:created', got %s", bus.calls[0])
	}

	// Queue should have received a chat.persist job
	queue.mu.Lock()
	queueJobs := len(queue.jobs)
	queue.mu.Unlock()
	if queueJobs != 1 {
		t.Errorf("expected 1 queue job, got %d", queueJobs)
	}
	if queueJobs > 0 {
		job := queue.jobs[0]
		if job.Type != "chat.persist" {
			t.Errorf("expected job type 'chat.persist', got %s", job.Type)
		}
		if job.ID != dto.UUID {
			t.Errorf("expected job ID %s, got %s", dto.UUID, job.ID)
		}
	}
}

func TestMessageService_Send_WithMentions(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })

	svc.SetEventBus(bus)
	svc.SetJobQueue(queue)

	mentions := []string{"bob", "charlie"}
	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Hey @bob and @charlie!", "", "", mentions)
	assertNoError(t, err)

	if len(dto.Mentions) != 2 {
		t.Errorf("expected 2 mentions, got %d", len(dto.Mentions))
	}

	// Verify mentions are in the job payload
	if len(queue.jobs) > 0 {
		var payload struct {
			Mentions []string `json:"mentions"`
		}
		if err := json.Unmarshal(queue.jobs[0].Payload, &payload); err != nil {
			t.Fatalf("failed to unmarshal job payload: %v", err)
		}
		if len(payload.Mentions) != 2 {
			t.Errorf("expected 2 mentions in job payload, got %d", len(payload.Mentions))
		}
	}
}

func TestMessageService_Send_WithClientNonce(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Hello", "", "nonce-123", nil)
	assertNoError(t, err)

	if dto.ClientNonce != "nonce-123" {
		t.Errorf("expected client_nonce 'nonce-123', got %s", dto.ClientNonce)
	}
}

func TestMessageService_Send_WithReplyTo(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })

	// First send a message to use as parent
	parent, err := svc.Send(textUUID, testActorWithUUID("bob", "uuid-bob"), "Parent message", "", "", nil)
	assertNoError(t, err)

	// Reset fakes to isolate the reply send
	bus.reset()
	queue.reset()

	// Send a reply
	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Reply message", parent.UUID, "", nil)
	assertNoError(t, err)

	if dto.ReplyTo != parent.UUID {
		t.Errorf("expected reply_to %s, got %s", parent.UUID, dto.ReplyTo)
	}
}

func TestMessageService_Send_InvalidReplyTo(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })

	_, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Reply message", "nonexistent-uuid", "", nil)
	assertErrorCode(t, err, pkg.INVALID_PARAMS)
}

func TestMessageService_Send_EmptyContent(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	_, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "   ", "", "", nil)
	assertErrorCode(t, err, pkg.INVALID_PARAMS)
}

func TestMessageService_Send_RejectsEmptyActor(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)
	_, err := svc.Send(textUUID, MessageActor{}, "hello", "", "", nil)
	var appErr *pkg.AppError
	if !errors.As(err, &appErr) || appErr.Code != pkg.TOKEN_WRONG {
		t.Fatalf("want TOKEN_WRONG, got %v", err)
	}
}

func TestMessageService_Send_TooLongContent(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	long := strings.Repeat("a", MaxMessageRunes+1)
	_, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), long, "", "", nil)
	assertErrorCode(t, err, pkg.INVALID_PARAMS)
}

func TestMessageService_Send_MaxRunesBoundary(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	// Exactly 2000 runes — should succeed
	content := strings.Repeat("a", MaxMessageRunes)
	if utf8.RuneCountInString(content) != MaxMessageRunes {
		t.Fatalf("expected %d runes, got %d", MaxMessageRunes, utf8.RuneCountInString(content))
	}
	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), content, "", "", nil)
	assertNoError(t, err)
	if dto == nil {
		t.Fatal("expected non-nil DTO")
	}

	// 2001 runes — should fail
	contentTooLong := content + "a"
	_, err = svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), contentTooLong, "", "", nil)
	assertErrorCode(t, err, pkg.INVALID_PARAMS)
}

func TestMessageService_Send_VoiceRoom(t *testing.T) {
	svc, _, _, roomRepo, _ := setupMessageServiceTest(t)
	voiceUUID := mustFindVoiceUUID(roomRepo)
	if voiceUUID == "" {
		t.Fatal("voice room not found")
	}

	_, err := svc.Send(voiceUUID, testActorWithUUID("alice", "uuid-alice"), "Hello", "", "", nil)
	assertErrorCode(t, err, pkg.FORBIDDEN)
}

func TestMessageService_Send_RoomNotFound(t *testing.T) {
	svc, _, _, _, _ := setupMessageServiceTest(t)

	_, err := svc.Send("nonexistent-uuid", testActorWithUUID("alice", "uuid-alice"), "Hello", "", "", nil)
	assertErrorCode(t, err, pkg.NOT_FOUND)
}

func TestMessageService_Send_QueueFallback(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })

	svc.SetEventBus(bus)
	svc.SetJobQueue(queue)
	// Make the queue return an error so sync fallback kicks in
	queue.err = errors.New("nats unavailable")

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Fallback test", "", "", nil)
	assertNoError(t, err)

	// Broadcast still happened
	if len(bus.calls) != 1 {
		t.Errorf("expected 1 bus call, got %d", len(bus.calls))
	}

	// Message should be persisted directly (sync fallback)
	msg, err := svc.msgRepo.GetByUUID(dto.UUID)
	assertNoError(t, err)
	if msg == nil || msg.Content != "Fallback test" {
		t.Errorf("expected message to be persisted, got %+v", msg)
	}
}

func TestMessageService_Send_NoBusNoQueue(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)
	// Remove bus and queue to test bare mode
	svc.SetEventBus(nil)
	svc.SetJobQueue(nil)

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Bare mode", "", "", nil)
	assertNoError(t, err)

	// Should have been persisted synchronously
	msg, err := svc.msgRepo.GetByUUID(dto.UUID)
	assertNoError(t, err)
	if msg == nil || msg.Content != "Bare mode" {
		t.Errorf("expected message to be persisted in bare mode, got %+v", msg)
	}
}

func TestMessageService_Send_RejectsSyncWriteOnDataPlane(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })
	svc.SetEventBus(bus)
	svc.SetJobQueue(queue)
	svc.SetSyncWriteAllowed(false)
	queue.err = errors.New("nats unavailable")

	_, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Worker must not write", "", "", nil)
	if err == nil {
		t.Fatal("expected data-plane sync-write rejection")
	}
	if len(bus.calls) != 1 {
		t.Fatalf("expected broadcast to still happen, got %d calls", len(bus.calls))
	}
}

// ─── Edit Tests ───

func TestMessageService_Edit_Success(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Original", "", "", nil)
	assertNoError(t, err)

	bus.reset()
	queue.reset()
	svc.SetEventBus(bus)
	svc.SetJobQueue(queue)

	edited, err := svc.Edit(textUUID, dto.UUID, testActorWithUUID("alice", "uuid-alice"), "Edited content")
	assertNoError(t, err)
	if edited.Content != "Edited content" {
		t.Errorf("expected 'Edited content', got %s", edited.Content)
	}
	if edited.EditedAt == nil {
		t.Error("expected non-nil EditedAt")
	}

	// Bus got message:updated
	if len(bus.calls) != 1 || bus.calls[0] != protocol.EventMessageUpdated {
		t.Errorf("expected bus event 'message:updated', got %v", bus.calls)
	}

	// Queue got chat.mutate
	if len(queue.jobs) != 1 || queue.jobs[0].Type != "chat.mutate" {
		t.Errorf("expected 1 chat.mutate job, got %d jobs: %+v", len(queue.jobs), queue.jobs)
	}
}

func TestMessageService_Edit_EmptyContent(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Original", "", "", nil)
	assertNoError(t, err)

	_, err = svc.Edit(textUUID, dto.UUID, testActorWithUUID("alice", "uuid-alice"), "  ")
	assertErrorCode(t, err, pkg.INVALID_PARAMS)
}

func TestMessageService_Edit_NotAuthor(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Original", "", "", nil)
	assertNoError(t, err)

	_, err = svc.Edit(textUUID, dto.UUID, testActorWithUUID("bob", "uuid-bob"), "Hacked content")
	assertErrorCode(t, err, pkg.FORBIDDEN)
}

func TestMessageService_EditDelete_UsesAuthorUUIDAfterRename(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Original", "", "", nil)
	assertNoError(t, err)
	if dto.AuthorUUID != "uuid-alice" {
		t.Fatalf("expected author_uuid uuid-alice, got %s", dto.AuthorUUID)
	}

	// 同一用户改名后仍可按 UUID 编辑。
	renamed := testActorWithUUID("alice-renamed", "uuid-alice")
	edited, err := svc.Edit(textUUID, dto.UUID, renamed, "Edited after rename")
	assertNoError(t, err)
	if edited.AuthorUUID != "uuid-alice" {
		t.Errorf("expected edited author_uuid uuid-alice, got %s", edited.AuthorUUID)
	}

	// 同名但不同 UUID 的用户不能冒名编辑。
	_, err = svc.Edit(textUUID, dto.UUID, testActorWithUUID("alice-renamed", "uuid-eve"), "Hacked")
	assertErrorCode(t, err, pkg.FORBIDDEN)

	// 历史查询应带回稳定 UUID。
	items, _, _, err := svc.ListHistory(textUUID, renamed, "", 50, "")
	assertNoError(t, err)
	if len(items) != 1 || items[0].AuthorUUID != "uuid-alice" {
		t.Fatalf("expected history author_uuid uuid-alice, got %+v", items)
	}

	// 删除同样按 UUID 鉴权。
	err = svc.Delete(textUUID, dto.UUID, renamed, false)
	assertNoError(t, err)
}

func TestMessageService_Edit_NotFound(t *testing.T) {
	svc, _, _, _, _ := setupMessageServiceTest(t)

	_, err := svc.Edit("room-uuid", "nonexistent-uuid", testActorWithUUID("alice", "uuid-alice"), "Content")
	assertErrorCode(t, err, pkg.NOT_FOUND)
}

func TestMessageService_Edit_DeletedMessage(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)
	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "original", "", "", nil)
	assertNoError(t, err)
	assertNoError(t, svc.Delete(textUUID, dto.UUID, testActorWithUUID("alice", "uuid-alice"), false))

	_, err = svc.Edit(textUUID, dto.UUID, testActorWithUUID("alice", "uuid-alice"), "edited")
	var appErr *pkg.AppError
	if !errors.As(err, &appErr) || appErr.Code != pkg.NOT_FOUND {
		t.Fatalf("want NOT_FOUND, got %v", err)
	}
}

func TestMessageService_Edit_QueueFallback(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Original", "", "", nil)
	assertNoError(t, err)

	bus.reset()
	queue.err = errors.New("nats unavailable")

	_, err = svc.Edit(textUUID, dto.UUID, testActorWithUUID("alice", "uuid-alice"), "Sync edited")
	assertNoError(t, err)

	// Should be updated in DB
	msg, err := svc.msgRepo.GetByUUID(dto.UUID)
	assertNoError(t, err)
	if msg.Content != "Sync edited" {
		t.Errorf("expected content 'Sync edited', got %s", msg.Content)
	}
}

// ─── Delete Tests ───

func TestMessageService_Delete_Success(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "To be deleted", "", "", nil)
	assertNoError(t, err)

	bus.reset()
	queue.reset()
	svc.SetEventBus(bus)
	svc.SetJobQueue(queue)

	err = svc.Delete(textUUID, dto.UUID, testActorWithUUID("alice", "uuid-alice"), false)
	assertNoError(t, err)

	// Bus got message:deleted
	if len(bus.calls) != 1 || bus.calls[0] != protocol.EventMessageDeleted {
		t.Errorf("expected bus event 'message:deleted', got %v", bus.calls)
	}

	// Queue got chat.mutate
	if len(queue.jobs) != 1 || queue.jobs[0].Type != "chat.mutate" {
		t.Errorf("expected 1 chat.mutate job, got %d jobs", len(queue.jobs))
	}
}

func TestMessageService_Delete_OthersWithoutPermission(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "My message", "", "", nil)
	assertNoError(t, err)

	err = svc.Delete(textUUID, dto.UUID, testActorWithUUID("bob", "uuid-bob"), false)
	assertErrorCode(t, err, pkg.FORBIDDEN)
}

func TestMessageService_Delete_WithPermission(t *testing.T) {
	svc, _, queue, _, textUUID := setupMessageServiceTest(t)

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "My message", "", "", nil)
	assertNoError(t, err)

	svc.SetJobQueue(queue)
	err = svc.Delete(textUUID, dto.UUID, testActorWithUUID("moderator", "uuid-moderator"), true)
	assertNoError(t, err)

	// Queue should have a job
	if len(queue.jobs) < 1 {
		t.Error("expected at least 1 queue job")
	}
}

func TestMessageService_Delete_NotFound(t *testing.T) {
	svc, _, _, _, _ := setupMessageServiceTest(t)

	err := svc.Delete("room-uuid", "nonexistent-uuid", testActorWithUUID("alice", "uuid-alice"), false)
	assertErrorCode(t, err, pkg.NOT_FOUND)
}

func TestMessageService_Delete_QueueFallback(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "To be deleted sync", "", "", nil)
	assertNoError(t, err)

	svc.SetEventBus(bus)
	svc.SetJobQueue(queue)
	queue.err = errors.New("nats unavailable")

	err = svc.Delete(textUUID, dto.UUID, testActorWithUUID("alice", "uuid-alice"), false)
	assertNoError(t, err)

	// Broadcast still happened
	if len(bus.calls) != 1 {
		t.Errorf("expected 1 bus call after fallback, got %d", len(bus.calls))
	}

	// Message should be soft-deleted in DB
	// However, GORM filters soft-deleted by default, so GetByUUID should fail
	_, err = svc.msgRepo.GetByUUID(dto.UUID)
	if err == nil {
		t.Error("expected message to be soft-deleted (GetByUUID should fail)")
	}
}

// ─── React Tests ───

func TestMessageService_React_Success(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Reactable", "", "", nil)
	assertNoError(t, err)

	svc.SetEventBus(bus)
	svc.SetJobQueue(queue)

	err = svc.React(textUUID, dto.UUID, testActorWithUUID("bob", "uuid-bob"), "+1")
	assertNoError(t, err)

	// Bus got message:reaction
	if len(bus.calls) != 1 || bus.calls[0] != protocol.EventMessageReaction {
		t.Errorf("expected bus event 'message:reaction', got %v", bus.calls)
	}

	// Queue got chat.mutate
	if len(queue.jobs) != 1 || queue.jobs[0].Type != "chat.mutate" {
		t.Errorf("expected 1 chat.mutate job, got %d jobs", len(queue.jobs))
	}
}

func TestMessageService_React_EmptyEmoji(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Reactable", "", "", nil)
	assertNoError(t, err)

	err = svc.React(textUUID, dto.UUID, testActorWithUUID("bob", "uuid-bob"), "")
	assertErrorCode(t, err, pkg.INVALID_PARAMS)
}

func TestMessageService_React_NotFound(t *testing.T) {
	svc, _, _, _, _ := setupMessageServiceTest(t)

	err := svc.React("room-uuid", "nonexistent-uuid", testActorWithUUID("bob", "uuid-bob"), "+1")
	assertErrorCode(t, err, pkg.NOT_FOUND)
}

func TestMessageService_React_QueueFallback(t *testing.T) {
	svc, _, queue, _, textUUID := setupMessageServiceTest(t)

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Reactable", "", "", nil)
	assertNoError(t, err)

	queue.err = errors.New("nats unavailable")
	// Reset queue state from Send
	queue.reset()

	err = svc.React(textUUID, dto.UUID, testActorWithUUID("bob", "uuid-bob"), "+1")
	assertNoError(t, err)

	// Reaction should be persisted in DB
	reactions, err := svc.msgRepo.ListReactions([]string{dto.UUID})
	assertNoError(t, err)
	if len(reactions) != 1 {
		t.Errorf("expected 1 reaction, got %d", len(reactions))
	}
	if reactions[0].Emoji != "+1" {
		t.Errorf("expected emoji '+1', got %s", reactions[0].Emoji)
	}
	if reactions[0].UserID != "bob" {
		t.Errorf("expected user_id 'bob', got %s", reactions[0].UserID)
	}
}

// ─── Unreact Tests ───

func TestMessageService_Unreact_Success(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Reactable", "", "", nil)
	assertNoError(t, err)

	// Add reaction first (sync, no bus/queue needed)
	err = svc.React(textUUID, dto.UUID, testActorWithUUID("bob", "uuid-bob"), "+1")
	assertNoError(t, err)

	svc.SetEventBus(bus)
	svc.SetJobQueue(queue)

	err = svc.Unreact(textUUID, dto.UUID, testActorWithUUID("bob", "uuid-bob"), "+1")
	assertNoError(t, err)

	// Bus got message:reaction
	if len(bus.calls) != 1 || bus.calls[0] != protocol.EventMessageReaction {
		t.Errorf("expected bus event 'message:reaction', got %v", bus.calls)
	}

	// Queue got chat.mutate
	if len(queue.jobs) != 1 || queue.jobs[0].Type != "chat.mutate" {
		t.Errorf("expected 1 chat.mutate job, got %d jobs", len(queue.jobs))
	}
}

func TestMessageService_Unreact_EmptyEmoji(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Reactable", "", "", nil)
	assertNoError(t, err)

	err = svc.Unreact(textUUID, dto.UUID, testActorWithUUID("bob", "uuid-bob"), "")
	assertErrorCode(t, err, pkg.INVALID_PARAMS)
}

func TestMessageService_Unreact_QueueFallback(t *testing.T) {
	svc, _, queue, _, textUUID := setupMessageServiceTest(t)

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Reactable", "", "", nil)
	assertNoError(t, err)

	// Add reaction first
	err = svc.React(textUUID, dto.UUID, testActorWithUUID("bob", "uuid-bob"), "+1")
	assertNoError(t, err)

	queue.err = errors.New("nats unavailable")
	queue.reset()

	// Cancel the last reset's clearing by re-setting error
	queue.err = errors.New("nats unavailable")

	err = svc.Unreact(textUUID, dto.UUID, testActorWithUUID("bob", "uuid-bob"), "+1")
	assertNoError(t, err)

	// Reaction should be removed from DB
	reactions, err := svc.msgRepo.ListReactions([]string{dto.UUID})
	assertNoError(t, err)
	if len(reactions) != 0 {
		t.Errorf("expected 0 reactions after unreact, got %d", len(reactions))
	}
}

// ─── ListHistory Tests ───

func TestMessageService_ListHistory_Empty(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	items, hasMore, nextBefore, err := svc.ListHistory(textUUID, testActorWithUUID("alice", "uuid-alice"), "", 50, "")
	assertNoError(t, err)

	if len(items) != 0 {
		t.Errorf("expected 0 items, got %d", len(items))
	}
	if hasMore {
		t.Error("expected hasMore=false for empty room")
	}
	if nextBefore != "" {
		t.Errorf("expected empty nextBefore, got %s", nextBefore)
	}
}

func TestMessageService_ListHistory_ReturnsMessages(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	// Send 3 messages
	msg1, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "First", "", "", nil)
	assertNoError(t, err)
	_, err = svc.Send(textUUID, testActorWithUUID("bob", "uuid-bob"), "Second", "", "", nil)
	assertNoError(t, err)
	msg3, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Third", "", "", nil)
	assertNoError(t, err)

	items, hasMore, nextBefore, err := svc.ListHistory(textUUID, testActorWithUUID("alice", "uuid-alice"), "", 100, "")
	assertNoError(t, err)

	// Items should be in ASC order (oldest first)
	if len(items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(items))
	}
	if items[0].UUID != msg1.UUID {
		t.Errorf("expected first item UUID %s, got %s", msg1.UUID, items[0].UUID)
	}
	if items[2].UUID != msg3.UUID {
		t.Errorf("expected last item UUID %s, got %s", msg3.UUID, items[2].UUID)
	}

	if hasMore {
		t.Error("expected hasMore=false for 3 messages with limit 100")
	}
	if nextBefore != "" {
		t.Errorf("expected empty nextBefore, got %s", nextBefore)
	}
}

func TestMessageService_ListHistory_ClampLimit(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	// Send messages to test clamping
	for i := 0; i < 60; i++ {
		_, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "msg", "", "", nil)
		assertNoError(t, err)
	}

	// limit = 0 defaults to 100
	items, hasMore, nextBefore, err := svc.ListHistory(textUUID, testActorWithUUID("alice", "uuid-alice"), "", 0, "")
	assertNoError(t, err)
	if len(items) != 60 {
		t.Errorf("expected 60 items with default limit, got %d", len(items))
	}
	if hasMore {
		t.Error("expected hasMore=false for 60 messages")
	}
	if nextBefore != "" {
		t.Errorf("expected empty nextBefore, got %s", nextBefore)
	}

	// limit < 50 should clamp to 50
	items, hasMore, nextBefore, err = svc.ListHistory(textUUID, testActorWithUUID("alice", "uuid-alice"), "", 10, "")
	assertNoError(t, err)
	if len(items) != 50 {
		t.Errorf("expected 50 items (clamped from 10), got %d", len(items))
	}
	if !hasMore {
		t.Error("expected hasMore=true when more messages exist")
	}
	if nextBefore == "" {
		t.Error("expected non-empty nextBefore when hasMore")
	}
}

func TestMessageService_ListHistory_LimitCap(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	// Send 250 messages
	for i := 0; i < 250; i++ {
		_, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "msg", "", "", nil)
		assertNoError(t, err)
	}

	// limit > 200 should clamp to 200
	items, hasMore, nextBefore, err := svc.ListHistory(textUUID, testActorWithUUID("alice", "uuid-alice"), "", 1000, "")
	assertNoError(t, err)
	if len(items) != 200 {
		t.Errorf("expected 200 items (capped from 1000), got %d", len(items))
	}
	if !hasMore {
		t.Error("expected hasMore=true for 250 msgs with limit 200")
	}
	if nextBefore == "" {
		t.Error("expected non-empty nextBefore when hasMore")
	}
}

func TestMessageService_ListHistory_Pagination(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	// Send 120 messages (enough for 3 pages of 50)
	var uuids []string
	for i := 0; i < 120; i++ {
		dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "msg", "", "", nil)
		assertNoError(t, err)
		uuids = append(uuids, dto.UUID)
	}

	// First page: get 50 messages (limit clamped to 50 minimum)
	items, hasMore, nextBefore, err := svc.ListHistory(textUUID, testActorWithUUID("alice", "uuid-alice"), "", 50, "")
	assertNoError(t, err)
	if len(items) != 50 {
		t.Fatalf("expected 50 items on page 1, got %d", len(items))
	}
	if !hasMore {
		t.Error("expected hasMore=true on page 1")
	}
	if nextBefore == "" {
		t.Error("expected non-empty nextBefore on page 1")
	}

	// Second page: pass nextBefore
	items2, hasMore2, nextBefore2, err := svc.ListHistory(textUUID, testActorWithUUID("alice", "uuid-alice"), nextBefore, 50, "")
	assertNoError(t, err)
	if len(items2) != 50 {
		t.Fatalf("expected 50 items on page 2, got %d", len(items2))
	}
	if !hasMore2 {
		t.Error("expected hasMore=true on page 2")
	}

	// Third page: should get remaining 20
	items3, hasMore3, nextBefore3, err := svc.ListHistory(textUUID, testActorWithUUID("alice", "uuid-alice"), nextBefore2, 50, "")
	assertNoError(t, err)
	if len(items3) != 20 {
		t.Fatalf("expected 20 items on page 3, got %d", len(items3))
	}
	if hasMore3 {
		t.Error("expected hasMore=false on page 3")
	}
	if nextBefore3 != "" {
		t.Errorf("expected empty nextBefore on page 3, got %s", nextBefore3)
	}

	// Verify no duplicates across pages
	seen := make(map[string]bool)
	for _, item := range items {
		seen[item.UUID] = true
	}
	for _, item := range items2 {
		if seen[item.UUID] {
			t.Errorf("duplicate UUID %s across pages", item.UUID)
		}
		seen[item.UUID] = true
	}
	for _, item := range items3 {
		if seen[item.UUID] {
			t.Errorf("duplicate UUID %s across pages", item.UUID)
		}
		seen[item.UUID] = true
	}
	if len(seen) != 120 {
		t.Errorf("expected 120 unique messages across pages, got %d", len(seen))
	}
}

// ─── PersistFromJob Tests ───

func TestMessageService_PersistFromJob_Success(t *testing.T) {
	svc, _, _, _, _ := setupMessageServiceTest(t)

	now := time.Now().UTC()
	payload, err := json.Marshal(map[string]interface{}{
		"uuid":       uuid.New().String(),
		"room_uuid":  uuid.New().String(),
		"author_id":  "alice",
		"content":    "Persisted from job",
		"reply_to":   "",
		"mentions":   []string{},
		"created_at": now,
	})
	assertNoError(t, err)

	err = svc.PersistFromJob(payload)
	assertNoError(t, err)
}

func TestMessageService_PersistFromJob_WithMentions(t *testing.T) {
	svc, _, _, _, _ := setupMessageServiceTest(t)

	now := time.Now().UTC()
	payload, err := json.Marshal(map[string]interface{}{
		"uuid":       uuid.New().String(),
		"room_uuid":  uuid.New().String(),
		"author_id":  "alice",
		"content":    "Persisted with mentions",
		"reply_to":   "",
		"mentions":   []string{"bob", "charlie"},
		"created_at": now,
	})
	assertNoError(t, err)

	err = svc.PersistFromJob(payload)
	assertNoError(t, err)
}

func TestMessageService_PersistFromJob_InvalidPayload(t *testing.T) {
	svc, _, _, _, _ := setupMessageServiceTest(t)

	err := svc.PersistFromJob([]byte("invalid json"))
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func TestMessageService_JobWritesRejectedOnDataPlane(t *testing.T) {
	svc, _, _, _, _ := setupMessageServiceTest(t)
	svc.SetSyncWriteAllowed(false)

	now := time.Now().UTC()
	payload, err := json.Marshal(map[string]interface{}{
		"uuid":       uuid.New().String(),
		"room_uuid":  uuid.New().String(),
		"author_id":  "alice",
		"content":    "must not persist",
		"reply_to":   "",
		"mentions":   []string{},
		"created_at": now,
	})
	assertNoError(t, err)
	if err := svc.PersistFromJob(payload); err == nil {
		t.Fatal("expected data-plane persist job to be rejected")
	}

	mutatePayload, _ := json.Marshal(map[string]interface{}{
		"action":       "edit",
		"message_uuid": uuid.New().String(),
		"content":      "must not mutate",
		"room_uuid":    uuid.New().String(),
		"author_id":    "alice",
	})
	if err := svc.MutateFromJob(mutatePayload); err == nil {
		t.Fatal("expected data-plane mutate job to be rejected")
	}
}

// ─── MutateFromJob Tests ───

func TestMessageService_MutateFromJob_Edit(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	// Create a message first
	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Original", "", "", nil)
	assertNoError(t, err)

	now := time.Now().UTC()
	payload, err := json.Marshal(map[string]interface{}{
		"action":       "edit",
		"message_uuid": dto.UUID,
		"content":      "Edited from job",
		"timestamp":    now,
	})
	assertNoError(t, err)

	err = svc.MutateFromJob(payload)
	assertNoError(t, err)

	msg, err := svc.msgRepo.GetByUUID(dto.UUID)
	assertNoError(t, err)
	if msg.Content != "Edited from job" {
		t.Errorf("expected 'Edited from job', got %s", msg.Content)
	}
}

func TestMessageService_MutateFromJob_Delete(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "To be deleted", "", "", nil)
	assertNoError(t, err)

	payload, err := json.Marshal(map[string]interface{}{
		"action":       "delete",
		"message_uuid": dto.UUID,
	})
	assertNoError(t, err)

	err = svc.MutateFromJob(payload)
	assertNoError(t, err)

	// Message should be soft-deleted
	_, err = svc.msgRepo.GetByUUID(dto.UUID)
	if err == nil {
		t.Error("expected message to be soft-deleted")
	}
}

func TestMessageService_MutateFromJob_React(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "Reactable", "", "", nil)
	assertNoError(t, err)

	payload, err := json.Marshal(map[string]interface{}{
		"action":       "react",
		"message_uuid": dto.UUID,
		"user_id":      "bob",
		"emoji":        "+1",
	})
	assertNoError(t, err)

	err = svc.MutateFromJob(payload)
	assertNoError(t, err)

	reactions, err := svc.msgRepo.ListReactions([]string{dto.UUID})
	assertNoError(t, err)
	if len(reactions) != 1 {
		t.Errorf("expected 1 reaction, got %d", len(reactions))
	}
}

func TestMessageService_MutateFromJob_UnknownAction(t *testing.T) {
	svc, _, _, _, _ := setupMessageServiceTest(t)

	payload, err := json.Marshal(map[string]interface{}{
		"action": "unknown_action",
	})
	assertNoError(t, err)

	err = svc.MutateFromJob(payload)
	if err == nil {
		t.Fatal("expected error for unknown action")
	}
}

func TestMessageService_MutateFromJob_InvalidPayload(t *testing.T) {
	svc, _, _, _, _ := setupMessageServiceTest(t)

	err := svc.MutateFromJob([]byte("invalid json"))
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

// ─── Search Tests ───

func TestMessageService_Search(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	if _, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "alpha needle one", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Send(textUUID, testActorWithUUID("bob", "uuid-bob"), "plain message", "", "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Send(textUUID, testActorWithUUID("carol", "uuid-carol"), "beta needle two", "", "", nil); err != nil {
		t.Fatal(err)
	}

	items, err := svc.Search(textUUID, testActorWithUUID("alice", "uuid-alice"), "needle", "")
	assertNoError(t, err)
	if len(items) != 2 {
		t.Fatalf("expected 2 search results, got %d", len(items))
	}
}

func TestMessageService_Search_RejectsVoiceRoom(t *testing.T) {
	svc, _, _, roomRepo, _ := setupMessageServiceTest(t)
	voiceUUID := mustFindVoiceUUID(roomRepo)
	_, err := svc.Search(voiceUUID, testActorWithUUID("alice", "uuid-alice"), "needle", "")
	assertErrorCode(t, err, pkg.FORBIDDEN)
}

// ─── Domain-scoped broadcast room key tests ───

func TestMessageService_Send_BroadcastUsesDomainScopedKey(t *testing.T) {
	svc, bus, _, roomRepo, _ := setupMessageServiceTest(t)
	svc.SetEventBus(bus)

	domainRoomUUID := addDomainTextRoom(roomRepo, "domain-text-room", "domain-abc")

	_, err := svc.Send(domainRoomUUID, testActorWithUUID("alice", "uuid-alice"), "hello", "", "", nil)
	assertNoError(t, err)

	if len(bus.rooms) != 1 {
		t.Fatalf("expected 1 broadcast, got %d", len(bus.rooms))
	}
	if bus.rooms[0] != "domain-abc:domain-text-room" {
		t.Errorf("expected domain-scoped room key 'domain-abc:domain-text-room', got %q", bus.rooms[0])
	}
}

func TestMessageService_Send_BroadcastUsesPlainKeyForPlatformRoom(t *testing.T) {
	svc, bus, _, _, textUUID := setupMessageServiceTest(t)
	svc.SetEventBus(bus)

	_, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "hello", "", "", nil)
	assertNoError(t, err)

	if len(bus.rooms) != 1 {
		t.Fatalf("expected 1 broadcast, got %d", len(bus.rooms))
	}
	// Platform room (no DomainUUID) should use plain room name
	if bus.rooms[0] != "test-text-room" {
		t.Errorf("expected plain room key 'test-text-room', got %q", bus.rooms[0])
	}
}

func TestMessageService_Edit_BroadcastUsesDomainScopedKey(t *testing.T) {
	svc, bus, _, roomRepo, _ := setupMessageServiceTest(t)
	svc.SetEventBus(bus)

	domainRoomUUID := addDomainTextRoom(roomRepo, "domain-room", "domain-xyz")

	dto, err := svc.Send(domainRoomUUID, testActorWithUUID("alice", "uuid-alice"), "orig", "", "", nil)
	assertNoError(t, err)

	// Reset to only track the Edit broadcast
	bus.reset()

	_, err = svc.Edit(domainRoomUUID, dto.UUID, testActorWithUUID("alice", "uuid-alice"), "edited")
	assertNoError(t, err)

	if len(bus.rooms) != 1 {
		t.Fatalf("expected 1 broadcast, got %d", len(bus.rooms))
	}
	if bus.rooms[0] != "domain-xyz:domain-room" {
		t.Errorf("expected domain-scoped key, got %q", bus.rooms[0])
	}
}

func TestMessageService_Delete_BroadcastUsesDomainScopedKey(t *testing.T) {
	svc, bus, _, roomRepo, _ := setupMessageServiceTest(t)
	svc.SetEventBus(bus)

	domainRoomUUID := addDomainTextRoom(roomRepo, "domain-delete-room", "domain-del")
	dto, err := svc.Send(domainRoomUUID, testActorWithUUID("alice", "uuid-alice"), "orig", "", "", nil)
	assertNoError(t, err)

	bus.reset()
	assertNoError(t, svc.Delete(domainRoomUUID, dto.UUID, testActorWithUUID("alice", "uuid-alice"), false))

	if len(bus.calls) != 1 || bus.calls[0] != protocol.EventMessageDeleted {
		t.Fatalf("expected message:deleted broadcast, got %v", bus.calls)
	}
	if bus.rooms[0] != "domain-del:domain-delete-room" {
		t.Errorf("expected domain-scoped key, got %q", bus.rooms[0])
	}
}

func TestMessageService_React_BroadcastUsesDomainScopedKey(t *testing.T) {
	svc, bus, _, roomRepo, _ := setupMessageServiceTest(t)
	svc.SetEventBus(bus)

	domainRoomUUID := addDomainTextRoom(roomRepo, "domain-react-room", "domain-react")
	dto, err := svc.Send(domainRoomUUID, testActorWithUUID("alice", "uuid-alice"), "orig", "", "", nil)
	assertNoError(t, err)

	bus.reset()
	assertNoError(t, svc.React(domainRoomUUID, dto.UUID, testActorWithUUID("alice", "uuid-alice"), "+1"))

	if len(bus.calls) != 1 || bus.calls[0] != protocol.EventMessageReaction {
		t.Fatalf("expected message:reaction broadcast, got %v", bus.calls)
	}
	if bus.rooms[0] != "domain-react:domain-react-room" {
		t.Errorf("expected domain-scoped key, got %q", bus.rooms[0])
	}
}

func TestMessageService_Unreact_BroadcastUsesDomainScopedKey(t *testing.T) {
	svc, bus, _, roomRepo, _ := setupMessageServiceTest(t)
	svc.SetEventBus(bus)

	domainRoomUUID := addDomainTextRoom(roomRepo, "domain-unreact-room", "domain-unreact")
	dto, err := svc.Send(domainRoomUUID, testActorWithUUID("alice", "uuid-alice"), "orig", "", "", nil)
	assertNoError(t, err)
	assertNoError(t, svc.React(domainRoomUUID, dto.UUID, testActorWithUUID("alice", "uuid-alice"), "+1"))

	bus.reset()
	assertNoError(t, svc.Unreact(domainRoomUUID, dto.UUID, testActorWithUUID("alice", "uuid-alice"), "+1"))

	if len(bus.calls) != 1 || bus.calls[0] != protocol.EventMessageReaction {
		t.Fatalf("expected message:reaction broadcast, got %v", bus.calls)
	}
	if bus.rooms[0] != "domain-unreact:domain-unreact-room" {
		t.Errorf("expected domain-scoped key, got %q", bus.rooms[0])
	}
}

// ─── Durability & Compensation Tests ───

func TestMessageService_Send_BroadcastFailurePersistsSync(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	t.Cleanup(func() { bus.reset(); queue.reset() })

	svc.SetEventBus(bus)
	svc.SetJobQueue(queue)
	bus.err = errors.New("bus down")

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "durable message", "", "", nil)
	assertNoError(t, err)

	msg, err := svc.msgRepo.GetByUUID(dto.UUID)
	assertNoError(t, err)
	if msg.Content != "durable message" {
		t.Fatalf("expected sync-persisted message, got %q", msg.Content)
	}
	if len(queue.jobs) != 0 {
		t.Fatalf("expected no async job after broadcast failure, got %d", len(queue.jobs))
	}
}

func TestMessageService_PersistFromJob_Idempotent(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	dto, err := svc.Send(textUUID, testActorWithUUID("alice", "uuid-alice"), "already persisted", "", "", nil)
	assertNoError(t, err)

	payload, err := json.Marshal(map[string]interface{}{
		"uuid":        dto.UUID,
		"room_uuid":   textUUID,
		"author_id":   "alice",
		"author_uuid": "uuid-alice",
		"content":     "already persisted",
		"mentions":    []string{},
		"created_at":  dto.CreatedAt,
	})
	assertNoError(t, err)
	assertNoError(t, svc.PersistFromJob(payload))

	msg, err := svc.msgRepo.GetByUUID(dto.UUID)
	assertNoError(t, err)
	if msg.Content != "already persisted" {
		t.Fatalf("unexpected content %q", msg.Content)
	}
}

func TestMessageService_MutateFromJob_EditUpsertsMissingMessage(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	msgUUID := uuid.New().String()
	now := time.Now().UTC()
	payload, err := json.Marshal(map[string]interface{}{
		"action":       "edit",
		"message_uuid": msgUUID,
		"room_uuid":    textUUID,
		"author_id":    "alice",
		"author_uuid":  "uuid-alice",
		"content":      "recovered edit",
		"timestamp":    now,
	})
	assertNoError(t, err)
	assertNoError(t, svc.MutateFromJob(payload))

	msg, err := svc.msgRepo.GetByUUID(msgUUID)
	assertNoError(t, err)
	if msg.Content != "recovered edit" {
		t.Fatalf("expected upserted edit content, got %q", msg.Content)
	}
}

func TestMessageService_MutateFromJob_DeleteUpsertsMissingMessage(t *testing.T) {
	svc, _, _, _, textUUID := setupMessageServiceTest(t)

	msgUUID := uuid.New().String()
	payload, err := json.Marshal(map[string]interface{}{
		"action":       "delete",
		"message_uuid": msgUUID,
		"room_uuid":    textUUID,
		"author_id":    "alice",
		"author_uuid":  "uuid-alice",
		"timestamp":    time.Now().UTC(),
	})
	assertNoError(t, err)
	assertNoError(t, svc.MutateFromJob(payload))

	if _, err := svc.msgRepo.GetByUUID(msgUUID); err == nil {
		t.Fatal("expected upserted message to be soft-deleted")
	}
}

func TestMessageService_ListHistory_PlatformPasswordRoomRejectsWrongPassword(t *testing.T) {
	svc, _, _, roomRepo, _ := setupMessageServiceTest(t)
	roomUUID := uuid.New().String()
	hashed, _ := pkg.HashPassword("secret")
	roomRepo.mu.Lock()
	roomRepo.rooms[roomUUID] = &model.Room{
		UUID:       roomUUID,
		Name:       "private-text",
		Type:       model.RoomTypeText,
		DomainUUID: "",
		Password:   hashed,
	}
	roomRepo.mu.Unlock()

	actor := MessageActor{Identity: "bob", UserUUID: "uuid-bob"}
	_, _, _, err := svc.ListHistory(roomUUID, actor, "", 100, "wrong")
	var appErr *pkg.AppError
	if !errors.As(err, &appErr) || appErr.Code != pkg.FORBIDDEN {
		t.Fatalf("want FORBIDDEN, got %v", err)
	}
}

func TestMessageService_ListHistory_PlatformPasswordRoomAllowsCorrectPassword(t *testing.T) {
	svc, _, _, roomRepo, _ := setupMessageServiceTest(t)
	roomUUID := uuid.New().String()
	hashed, _ := pkg.HashPassword("secret")
	roomRepo.mu.Lock()
	roomRepo.rooms[roomUUID] = &model.Room{
		UUID:       roomUUID,
		Name:       "private-text",
		Type:       model.RoomTypeText,
		DomainUUID: "",
		Password:   hashed,
	}
	roomRepo.mu.Unlock()

	actor := MessageActor{Identity: "bob", UserUUID: "uuid-bob"}
	if _, _, _, err := svc.ListHistory(roomUUID, actor, "", 100, "secret"); err != nil {
		t.Fatalf("want nil, got %v", err)
	}
}

// ─── F4（t30）：MarkRoomRead 的 message_uuid 归属校验 ───

// setupMarkRoomReadTest 构造带真实 DB 的 MessageService + 未读游标仓储，
// 返回 service、text 房间 UUID 与一个已落库的消息 UUID。
func setupMarkRoomReadTest(t *testing.T) (*MessageService, *gorm.DB, string, string) {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open in-memory db: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = sqlDB.Close() })
	}
	if err := db.AutoMigrate(&model.Message{}, &model.RoomReadCursor{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	roomRepo := newMemRoomRepo()
	var textUUID string
	for uuid, r := range roomRepo.rooms {
		if r.Type == model.RoomTypeText {
			textUUID = uuid
			break
		}
	}
	if textUUID == "" {
		t.Fatal("no text room seeded in memRoomRepo")
	}

	svc := NewMessageService(repository.NewMessageRepository(db), roomRepo, allowAllDomainMembers{}, nil)
	svc.SetRoomReadCursorRepo(repository.NewRoomReadCursorRepository(db))

	// 种一条归属 textUUID 的消息。
	msgUUID := "msg-in-room"
	if err := db.Create(&model.Message{
		UUID: msgUUID, RoomUUID: textUUID, AuthorID: "author", AuthorUUID: "author-uuid",
		Content: "hello", ConversationType: model.ConversationTypeRoom,
	}).Error; err != nil {
		t.Fatalf("seed message: %v", err)
	}

	return svc, db, textUUID, msgUUID
}

// TestMarkRoomRead_RejectsMissingMessage 断言不存在的 message_uuid 被拒绝，
// 且不会落任何游标行（防脏值）。
func TestMarkRoomRead_RejectsMissingMessage(t *testing.T) {
	svc, db, roomUUID, _ := setupMarkRoomReadTest(t)

	err := svc.MarkRoomRead("user-1", roomUUID, "no-such-message")
	if err == nil {
		t.Fatal("expected error for non-existent message_uuid")
	}
	appErr, ok := err.(*pkg.AppError)
	if !ok {
		t.Fatalf("err = %v (%T), want *pkg.AppError", err, err)
	}
	if appErr.Code != pkg.INVALID_PARAMS {
		t.Fatalf("code = %d, want INVALID_PARAMS(%d)", appErr.Code, pkg.INVALID_PARAMS)
	}

	var n int64
	if err := db.Model(&model.RoomReadCursor{}).Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("cursor rows = %d, want 0 (dirty value must not be written)", n)
	}
}

// TestMarkRoomRead_RejectsMessageFromOtherRoom 断言「消息存在但属于其它房间」被拒绝。
func TestMarkRoomRead_RejectsMessageFromOtherRoom(t *testing.T) {
	svc, db, roomUUID, _ := setupMarkRoomReadTest(t)

	const otherRoom = "other-room-uuid"
	if err := db.Create(&model.Message{
		UUID: "msg-other-room", RoomUUID: otherRoom, AuthorID: "author", AuthorUUID: "author-uuid",
		Content: "elsewhere", ConversationType: model.ConversationTypeRoom,
	}).Error; err != nil {
		t.Fatalf("seed other-room message: %v", err)
	}

	err := svc.MarkRoomRead("user-1", roomUUID, "msg-other-room")
	if err == nil {
		t.Fatal("expected error for message belonging to another room")
	}
	appErr, ok := err.(*pkg.AppError)
	if !ok {
		t.Fatalf("err = %v (%T), want *pkg.AppError", err, err)
	}
	if appErr.Code != pkg.INVALID_PARAMS {
		t.Fatalf("code = %d, want INVALID_PARAMS(%d)", appErr.Code, pkg.INVALID_PARAMS)
	}

	var n int64
	if err := db.Model(&model.RoomReadCursor{}).Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("cursor rows = %d, want 0", n)
	}
}

// TestMarkRoomRead_AcceptsValidMessage 断言合法消息被正常写入游标。
func TestMarkRoomRead_AcceptsValidMessage(t *testing.T) {
	svc, db, roomUUID, msgUUID := setupMarkRoomReadTest(t)

	if err := svc.MarkRoomRead("user-1", roomUUID, msgUUID); err != nil {
		t.Fatalf("MarkRoomRead valid message: %v", err)
	}

	var rows []model.RoomReadCursor
	if err := db.Where("user_uuid = ? AND room_uuid = ?", "user-1", roomUUID).Find(&rows).Error; err != nil {
		t.Fatalf("query cursor: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("cursor rows = %d, want 1", len(rows))
	}
	if rows[0].LastReadMessageUUID != msgUUID {
		t.Fatalf("last_read_message_uuid = %q, want %q", rows[0].LastReadMessageUUID, msgUUID)
	}
}

// TestMarkRoomRead_RejectsEmptyMessageUUID 断言空 message_uuid 被拒绝。
//
// 历史上 service 曾有「空值 = 只标记房间已读」的宽松分支，但 handler 的
// `MessageUUID binding:"required"` 让它在 HTTP 路径下永远走不到，且会把
// last_read_message_uuid 写成空串污染跨端未读计算。该分支已删除，这里把
// 「message_uuid 必填」这一单一契约钉死，防止宽松语义被重新引入。
func TestMarkRoomRead_RejectsEmptyMessageUUID(t *testing.T) {
	svc, db, roomUUID, _ := setupMarkRoomReadTest(t)

	err := svc.MarkRoomRead("user-1", roomUUID, "")
	if err == nil {
		t.Fatal("expected error for empty message_uuid")
	}
	appErr, ok := err.(*pkg.AppError)
	if !ok {
		t.Fatalf("err = %v (%T), want *pkg.AppError", err, err)
	}
	if appErr.Code != pkg.INVALID_PARAMS {
		t.Fatalf("code = %d, want INVALID_PARAMS(%d)", appErr.Code, pkg.INVALID_PARAMS)
	}

	var n int64
	if err := db.Model(&model.RoomReadCursor{}).Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Fatalf("cursor rows = %d, want 0 (empty uuid must not be written)", n)
	}
}

// ─── R3-1（t40）：/messages/unread 必须返回真实未读数 ───

// TestListUnreadCursors_IncludesRealUnreadCount 断言 unread_count 反映「游标之后、
// 非本人发送、未删除」的消息条数——这是修复「只减不增」的关键。
func TestListUnreadCursors_IncludesRealUnreadCount(t *testing.T) {
	svc, db, roomUUID, msgUUID := setupMarkRoomReadTest(t)

	// 把游标推进到种子消息（msgUUID）。
	if err := svc.MarkRoomRead("user-1", roomUUID, msgUUID); err != nil {
		t.Fatalf("MarkRoomRead: %v", err)
	}

	// 游标之后新增 3 条他人消息 + 1 条本人消息（本人不计入未读）。
	// 基准时间取游标消息的 created_at 之后，确保它们确实「在游标之后」。
	var cursorMsg model.Message
	if err := db.Where("uuid = ?", msgUUID).First(&cursorMsg).Error; err != nil {
		t.Fatalf("load cursor message: %v", err)
	}
	base := cursorMsg.CreatedAt.Add(time.Second)
	seed := func(uuid, author string, at time.Time) {
		t.Helper()
		if err := db.Create(&model.Message{
			UUID: uuid, RoomUUID: roomUUID, AuthorID: author, AuthorUUID: author,
			Content: "c", ConversationType: model.ConversationTypeRoom, CreatedAt: at,
		}).Error; err != nil {
			t.Fatalf("seed %s: %v", uuid, err)
		}
	}
	seed("unread-1", "other-a", base.Add(time.Minute))
	seed("unread-2", "other-b", base.Add(2*time.Minute))
	seed("unread-3", "other-a", base.Add(3*time.Minute))
	seed("mine-1", "user-1", base.Add(4*time.Minute)) // 本人发送，不计未读

	rows, err := svc.ListUnreadCursors("user-1")
	if err != nil {
		t.Fatalf("ListUnreadCursors: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	assertUnreadCount(t, rows[0].UnreadCount, 3)
}

// TestListUnreadCursors_ZeroWhenNoNewMessages 断言无新消息时未读数为 0。
func TestListUnreadCursors_ZeroWhenNoNewMessages(t *testing.T) {
	svc, _, roomUUID, msgUUID := setupMarkRoomReadTest(t)

	if err := svc.MarkRoomRead("user-1", roomUUID, msgUUID); err != nil {
		t.Fatalf("MarkRoomRead: %v", err)
	}

	rows, err := svc.ListUnreadCursors("user-1")
	if err != nil {
		t.Fatalf("ListUnreadCursors: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	assertUnreadCount(t, rows[0].UnreadCount, 0)
}

// TestListUnreadCursors_ExcludesDeletedMessages 断言软删除消息不计入未读。
func TestListUnreadCursors_ExcludesDeletedMessages(t *testing.T) {
	svc, db, roomUUID, msgUUID := setupMarkRoomReadTest(t)

	if err := svc.MarkRoomRead("user-1", roomUUID, msgUUID); err != nil {
		t.Fatalf("MarkRoomRead: %v", err)
	}
	var cursorMsg model.Message
	if err := db.Where("uuid = ?", msgUUID).First(&cursorMsg).Error; err != nil {
		t.Fatalf("load cursor message: %v", err)
	}
	base := cursorMsg.CreatedAt.Add(time.Second)
	for i, uuid := range []string{"del-1", "alive-1"} {
		if err := db.Create(&model.Message{
			UUID: uuid, RoomUUID: roomUUID, AuthorID: "other", AuthorUUID: "other",
			Content: "c", ConversationType: model.ConversationTypeRoom,
			CreatedAt: base.Add(time.Duration(i+1) * time.Minute),
		}).Error; err != nil {
			t.Fatalf("seed %s: %v", uuid, err)
		}
	}
	if err := svc.msgRepo.SoftDelete("del-1"); err != nil {
		t.Fatalf("SoftDelete: %v", err)
	}

	rows, err := svc.ListUnreadCursors("user-1")
	if err != nil {
		t.Fatalf("ListUnreadCursors: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	assertUnreadCount(t, rows[0].UnreadCount, 1)
}

// assertUnreadCount 断言未读计数指针非 nil 且等于 want。
// UnreadCount 是 *int64（nil 表示「计数未知」，见 R2-3），故不能直接与整数比较。
func assertUnreadCount(t *testing.T, got *int64, want int64) {
	t.Helper()
	if got == nil {
		t.Fatalf("unread_count = nil (unknown), want %d", want)
	}
	if *got != want {
		t.Fatalf("unread_count = %d, want %d", *got, want)
	}
}

// ─── t43（R2-1 / R2-2）：service 层真实路径探针 ───
//
// 这两条用例刻意走完整调用链（Send → job payload → PersistFromJob → 查库 →
// ListSinceHistory / MarkRoomRead → 查游标），而不是在仓储层直接传参。
// 原因：R2-1 与 R2-2 的缺陷特征都是「测试绿但功能不生效」——仓储层测试
// 直接构造 row 或传显式时间戳，正好绕过了出问题的装配代码。

// TestSendPersistsClientNonceThroughJobPath 覆盖 R2-1：
// Send 带 nonce → 走 job 队列 → PersistFromJob 落库 → 查库 ClientNonce 等于原值，
// 且 ListSinceHistory 返回的 DTO.client_nonce 也等于原值（前端双键去重依赖它）。
func TestSendPersistsClientNonceThroughJobPath(t *testing.T) {
	svc, bus, queue, _, textUUID := setupMessageServiceTest(t)
	// 关键：wire bus + queue，让 Send 走「广播 + 入队异步持久化」的真实主路径，
	// 而不是走 syncWriteAllowed 的同步兜底分支。
	svc.SetEventBus(bus)
	svc.SetJobQueue(queue)

	const nonce = "nonce-r2-1-probe"
	dto, err := svc.Send(textUUID, MessageActor{Identity: "alice", UserUUID: "uuid-alice"}, "hello", "", nonce, nil)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if dto.ClientNonce != nonce {
		t.Fatalf("Send DTO.ClientNonce = %q, want %q", dto.ClientNonce, nonce)
	}

	// 取出 Send 投递的 job payload，走真实的 PersistFromJob。
	// 注意：本函数内 bus 是 *fakeBus 变量，遮蔽了 bus 包名，故不写类型字面量。
	queue.mu.Lock()
	jobCount := len(queue.jobs)
	var jobPayload []byte
	if jobCount > 0 {
		jobPayload = queue.jobs[jobCount-1].Payload
	}
	queue.mu.Unlock()
	if jobCount == 0 {
		t.Fatal("Send did not enqueue a persist job")
	}
	if err := svc.PersistFromJob(jobPayload); err != nil {
		t.Fatalf("PersistFromJob: %v", err)
	}

	// 直接查库断言 client_nonce 已落库。
	stored, err := svc.msgRepo.GetByUUID(dto.UUID)
	if err != nil {
		t.Fatalf("GetByUUID: %v", err)
	}
	if stored.ClientNonce != nonce {
		t.Fatalf("persisted ClientNonce = %q, want %q (R2-1: job path must write client_nonce)",
			stored.ClientNonce, nonce)
	}

	// ListSinceHistory 是前端双键去重真正依赖的字段来源。
	since := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	items, _, err := svc.ListSinceHistory(textUUID, MessageActor{Identity: "alice", UserUUID: "uuid-alice"}, since, 100, "")
	if err != nil {
		t.Fatalf("ListSinceHistory: %v", err)
	}
	var found *MessageDTO
	for i := range items {
		if items[i].UUID == dto.UUID {
			found = &items[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("message %s not found in ListSinceHistory result", dto.UUID)
	}
	if found.ClientNonce != nonce {
		t.Fatalf("ListSinceHistory DTO.ClientNonce = %q, want %q (frontend dual-key dedup depends on this)",
			found.ClientNonce, nonce)
	}
}

// TestMarkRoomReadMonotonicByMessageTime 覆盖 R2-2：
// A 标记较新消息 → B 标记较旧消息 → 游标仍是较新那条，且 unread_count 不因此变大。
//
// 这条必须在 service 层跑：旧实现固定传 time.Now()，仓储层 CASE 恒取新值，
// 所以只有走 MarkRoomRead 才能暴露「后到的旧消息把游标回退」。
func TestMarkRoomReadMonotonicByMessageTime(t *testing.T) {
	svc, db, roomUUID, _ := setupMarkRoomReadTest(t)

	// 构造两条真实消息：older 早于 newer。
	base := time.Now().UTC().Add(-time.Hour)
	seed := func(uuid string, at time.Time) {
		t.Helper()
		if err := db.Create(&model.Message{
			UUID: uuid, RoomUUID: roomUUID, AuthorID: "other", AuthorUUID: "other",
			Content: "c", ConversationType: model.ConversationTypeRoom, CreatedAt: at,
		}).Error; err != nil {
			t.Fatalf("seed %s: %v", uuid, err)
		}
	}
	seed("r2-2-older", base.Add(1*time.Minute))
	seed("r2-2-newer", base.Add(10*time.Minute))

	// A 端：标记较新的消息。
	if err := svc.MarkRoomRead("user-1", roomUUID, "r2-2-newer"); err != nil {
		t.Fatalf("MarkRoomRead newer: %v", err)
	}
	// 模拟网络延迟后，B 端迟到的请求标记**更早**的消息。
	time.Sleep(10 * time.Millisecond)
	if err := svc.MarkRoomRead("user-1", roomUUID, "r2-2-older"); err != nil {
		t.Fatalf("MarkRoomRead older: %v", err)
	}

	// 游标必须仍是较新的那条（旧实现这里会落成 r2-2-older）。
	got, err := svc.readCursorRepo.Get("user-1", roomUUID)
	if err != nil {
		t.Fatalf("Get cursor: %v", err)
	}
	if got.LastReadMessageUUID != "r2-2-newer" {
		t.Fatalf("cursor rolled back: LastReadMessageUUID = %q, want r2-2-newer (R2-2: monotonicity must be by message time, not report time)",
			got.LastReadMessageUUID)
	}

	// unread_count 的口径校验：水位是 r2-2-newer 的 created_at（1 小时前），
	// 而 setupMarkRoomReadTest 种的 msg-in-room 是「当前时刻」，晚于水位，
	// 故未读数为 1。关键是**回退后的值不得比回退前更大**——若游标被旧消息
	// 覆盖成 r2-2-older（更早），水位前移会让 msg-in-room 之外还多出
	// r2-2-newer，未读变成 2。用 1 这个精确值同时钉住「游标没回退」。
	rows, err := svc.ListUnreadCursors("user-1")
	if err != nil {
		t.Fatalf("ListUnreadCursors: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	assertUnreadCount(t, rows[0].UnreadCount, 1)
}

// TestListUnreadCursors_UnknownCountIsNilNotZero 覆盖 R2-3：
// 计数查询失败时 UnreadCount 必须是 nil（未知），不能落 0（权威「已读完」）。
// 否则前端会把本地未读静默抹掉。
func TestListUnreadCursors_UnknownCountIsNilNotZero(t *testing.T) {
	svc, db, roomUUID, msgUUID := setupMarkRoomReadTest(t)

	if err := svc.MarkRoomRead("user-1", roomUUID, msgUUID); err != nil {
		t.Fatalf("MarkRoomRead: %v", err)
	}

	// 让计数查询必然失败：把 messages 表改名，COUNT 会报 no such table。
	if err := db.Migrator().RenameTable("messages", "messages_hidden"); err != nil {
		t.Fatalf("rename table: %v", err)
	}

	rows, err := svc.ListUnreadCursors("user-1")
	if err != nil {
		t.Fatalf("ListUnreadCursors must not fail when count fails: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1 (cursor must still be returned)", len(rows))
	}
	if rows[0].UnreadCount != nil {
		t.Fatalf("UnreadCount = %d, want nil (unknown must be distinguishable from authoritative 0)", *rows[0].UnreadCount)
	}
}

// ─── 发送幂等：uuid + client_nonce 双键（Review Focus 2 / t46） ───

// countMessages 统计 messages 表行数（绕过仓储，直接看落库事实）。
func countMessages(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&model.Message{}).Count(&n).Error; err != nil {
		t.Fatalf("count messages: %v", err)
	}
	return n
}

// idempotencyEnv 构造发送幂等测试环境。
//
// 三个关键点：
//   - 房间必须带 DomainUUID：否则 requireDomainMembership 直接 return nil，
//     第 ⑥ 条「非成员不得重放 nonce」就测不出鉴权。
//   - 必须注入 userRepo：否则 enrichAuthorDTO 静默跳过，第 ④ 条
//     「命中分支带 author_name」会变成永远为空的假断言。
//   - 必须注入 bus + queue：生产装配走「广播 → queue.Publish → 异步
//     PersistFromJob」。旧环境不带 queue，Send 全走 syncWriteAllowed
//     同步兜底，P0 幂等缺陷（job 未消费窗口）会被测试完全掩盖。
func idempotencyEnv(t *testing.T) (*MessageService, *gorm.DB, string, *fakeBus, *fakeQueue) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Message{}, &model.MessageReaction{}, &model.MessageMention{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	msgRepo := repository.NewMessageRepository(db)
	roomRepo := newMemRoomRepo()
	roomUUID := addDomainTextRoom(roomRepo, "idem-text-room", "domain-1")

	eventBus := &fakeBus{}
	queue := &fakeQueue{}
	svc := NewMessageService(msgRepo, roomRepo, fakeDomainChecker{members: map[string]bool{
		"uuid-alice": true,
		"uuid-bob":   true,
	}}, &testUserRepo{users: map[string]*model.User{
		"alice": {Name: "alice", DisplayName: "Alice"},
		"bob":   {Name: "bob", DisplayName: "Bob"},
	}})
	svc.SetEventBus(eventBus)
	svc.SetJobQueue(queue)
	// 默认内联消费：Send 仍走生产 queue 路径，但 worker 立即落库，
	// 让既有幂等测试保持原有断言语义。在途竞态测试通过 queue.setHold(true)
	// 显式暂停消费。
	queue.onPublish = func(job bus.JobEnvelope) error {
		return svc.PersistFromJob(job.Payload)
	}
	return svc, db, roomUUID, eventBus, queue
}

// ① 同 nonce 两次 Send → 只 1 行，两次返回同 uuid。
func TestMessageService_Send_SameNonceIsIdempotent(t *testing.T) {
	svc, db, roomUUID, _, _ := idempotencyEnv(t)
	actor := testActorWithUUID("alice", "uuid-alice")

	first, err := svc.Send(roomUUID, actor, "hello", "", "nonce-1", nil)
	assertNoError(t, err)
	if first == nil || first.UUID == "" {
		t.Fatal("first send returned empty uuid")
	}

	second, err := svc.Send(roomUUID, actor, "hello", "", "nonce-1", nil)
	assertNoError(t, err)
	if second == nil {
		t.Fatal("second send returned nil")
	}

	if first.UUID != second.UUID {
		t.Fatalf("retry returned different uuid: first=%s second=%s (must be the same message)", first.UUID, second.UUID)
	}
	if n := countMessages(t, db); n != 1 {
		t.Fatalf("messages rows = %d, want 1 (retry must not insert a second row)", n)
	}
}

// ⑧ P0：生产 queue 路径下，第一次 job 尚未消费时同 nonce 重试。
// 旧实现只查已落库消息 → 第二次 Send 生成新 uuid、再广播、再入队，
// job 消费后落两条。这里必须：广播/入队各一次、落库一条、两次返回同 uuid。
func TestMessageService_Send_SameNonceWhileJobPendingIsIdempotent(t *testing.T) {
	svc, db, roomUUID, eventBus, queue := idempotencyEnv(t)
	actor := testActorWithUUID("alice", "uuid-alice")
	const nonce = "nonce-job-in-flight"

	// 模拟消费者还没取走第一次 Send 的 job：queue.Publish 成功但不落库。
	queue.setHold(true)

	first, err := svc.Send(roomUUID, actor, "hello", "", nonce, nil)
	assertNoError(t, err)
	if first == nil || first.UUID == "" {
		t.Fatal("first send returned empty uuid")
	}
	if n := countMessages(t, db); n != 0 {
		t.Fatalf("messages rows before job consumption = %d, want 0 (queue must be pending)", n)
	}

	second, err := svc.Send(roomUUID, actor, "hello", "", nonce, nil)
	assertNoError(t, err)
	if second == nil {
		t.Fatal("second send returned nil")
	}
	if first.UUID != second.UUID {
		t.Fatalf("retry before job consumption returned different uuid: first=%s second=%s", first.UUID, second.UUID)
	}

	eventBus.mu.Lock()
	broadcasts := len(eventBus.payloads)
	eventBus.mu.Unlock()
	if broadcasts != 1 {
		t.Fatalf("broadcasts = %d, want 1 (retry must not re-broadcast)", broadcasts)
	}
	queue.mu.Lock()
	queued := len(queue.jobs)
	queue.mu.Unlock()
	if queued != 1 {
		t.Fatalf("queued jobs = %d, want 1 (retry must not enqueue a second persist job)", queued)
	}

	// 消费者最终处理第一次入队的 job；只能落一条，且 uuid 与两次返回一致。
	if err := queue.drain(); err != nil {
		t.Fatalf("drain queue: %v", err)
	}
	if n := countMessages(t, db); n != 1 {
		t.Fatalf("messages rows after job consumption = %d, want 1", n)
	}
	if _, err := svc.msgRepo.GetByUUID(second.UUID); err != nil {
		t.Fatalf("returned uuid %s was not persisted: %v", second.UUID, err)
	}
}

// ② 空 nonce 两次 Send → 2 行（空 nonce 不得互相命中）。
//
// 这是最大的坑：messages.client_nonce 默认空串，存量数据大量为空；
// 若查重不显式跳过空 nonce，按 client_nonce 相等去查重会把所有无 nonce
// 的消息判成同一条，第二条永远发不出去。
func TestMessageService_Send_EmptyNonceDoesNotDedupe(t *testing.T) {
	svc, db, roomUUID, _, _ := idempotencyEnv(t)
	actor := testActorWithUUID("alice", "uuid-alice")

	if _, err := svc.Send(roomUUID, actor, "first", "", "", nil); err != nil {
		t.Fatalf("first empty-nonce send: %v", err)
	}
	if _, err := svc.Send(roomUUID, actor, "second", "", "", nil); err != nil {
		t.Fatalf("second empty-nonce send: %v", err)
	}

	if n := countMessages(t, db); n != 2 {
		t.Fatalf("messages rows = %d, want 2 (empty nonce must never dedupe)", n)
	}
}

// ③ 不同 nonce 同内容两次 → 2 行。
func TestMessageService_Send_DifferentNonceSameContent(t *testing.T) {
	svc, db, roomUUID, _, _ := idempotencyEnv(t)
	actor := testActorWithUUID("alice", "uuid-alice")

	first, err := svc.Send(roomUUID, actor, "same content", "", "nonce-a", nil)
	assertNoError(t, err)
	second, err := svc.Send(roomUUID, actor, "same content", "", "nonce-b", nil)
	assertNoError(t, err)

	if first.UUID == second.UUID {
		t.Fatal("different nonce must produce different messages")
	}
	if n := countMessages(t, db); n != 2 {
		t.Fatalf("messages rows = %d, want 2", n)
	}
}

// ④⑤ 命中分支：DTO 必须带 author_name，且返回 ClientNonce 原值。
func TestMessageService_Send_RetryReturnsEnrichedDTO(t *testing.T) {
	svc, _, roomUUID, _, _ := idempotencyEnv(t)
	actor := testActorWithUUID("alice", "uuid-alice")

	if _, err := svc.Send(roomUUID, actor, "hello", "", "nonce-enrich", nil); err != nil {
		t.Fatalf("first send: %v", err)
	}

	retry, err := svc.Send(roomUUID, actor, "hello", "", "nonce-enrich", nil)
	assertNoError(t, err)

	if retry.AuthorName == "" {
		t.Fatal("retry DTO has empty AuthorName: hit branch must call enrichAuthorDTO")
	}
	if retry.ClientNonce != "nonce-enrich" {
		t.Fatalf("retry DTO ClientNonce = %q, want nonce-enrich", retry.ClientNonce)
	}
}

// ⑥ 无域权限 + 已存在 nonce → 仍返回 403（查重不得绕过鉴权）。
//
// 这条钉住查重的插入位置：若把查重挪到 requireDomainMembership 之前，
// 非成员重放一个已知 nonce 就能拿到 200 + 旧消息，鉴权被绕过。
func TestMessageService_Send_NonMemberCannotReplayNonce(t *testing.T) {
	svc, db, roomUUID, _, _ := idempotencyEnv(t)

	alice := testActorWithUUID("alice", "uuid-alice")
	if _, err := svc.Send(roomUUID, alice, "hello", "", "shared-nonce", nil); err != nil {
		t.Fatalf("alice send: %v", err)
	}

	mallory := testActorWithUUID("mallory", "uuid-mallory")
	_, err := svc.Send(roomUUID, mallory, "hello", "", "shared-nonce", nil)
	assertErrorCode(t, err, pkg.FORBIDDEN)

	if n := countMessages(t, db); n != 1 {
		t.Fatalf("messages rows = %d, want 1 (rejected replay must not insert)", n)
	}
}

// ⑦ 软删消息：查重 miss → 重新插入（正确行为，非 bug）。
//
// GetByRoomAndNonce 走 GORM 默认的 deleted_at IS NULL 过滤，因此已删消息
// 查不到，重试会重新发一条。若后人为此加 Unscoped 让查重命中，重试就会
// 返回一条已删除的消息——这条测试守住该语义。
func TestMessageService_Send_SoftDeletedNonceIsResent(t *testing.T) {
	svc, _, roomUUID, _, _ := idempotencyEnv(t)
	actor := testActorWithUUID("alice", "uuid-alice")

	first, err := svc.Send(roomUUID, actor, "to be deleted", "", "nonce-del", nil)
	assertNoError(t, err)
	if err := svc.msgRepo.SoftDelete(first.UUID); err != nil {
		t.Fatalf("soft delete: %v", err)
	}

	second, err := svc.Send(roomUUID, actor, "to be deleted", "", "nonce-del", nil)
	assertNoError(t, err)

	if second.UUID == first.UUID {
		t.Fatal("soft-deleted message must not be returned by dedup; retry should create a new message")
	}
}

// ⑨ P0-2：nonce 查重必须按作者隔离。同一房间不同用户复用同一 nonce，
// 两条消息都要广播、入队、落库，且各自拿到自己的 DTO。
func TestMessageService_Send_DifferentAuthorsSameNonceAreIndependent(t *testing.T) {
	svc, db, roomUUID, eventBus, queue := idempotencyEnv(t)
	const nonce = "shared-nonce-across-authors"

	alice := testActorWithUUID("alice", "uuid-alice")
	bob := testActorWithUUID("bob", "uuid-bob")
	first, err := svc.Send(roomUUID, alice, "alice message", "", nonce, nil)
	assertNoError(t, err)
	second, err := svc.Send(roomUUID, bob, "bob message", "", nonce, nil)
	assertNoError(t, err)

	if first == nil || second == nil {
		t.Fatal("both sends must return a DTO")
	}
	if first.UUID == second.UUID {
		t.Fatalf("different authors with same nonce must get different uuids, both=%s", first.UUID)
	}
	if first.AuthorUUID != alice.UserUUID || second.AuthorUUID != bob.UserUUID {
		t.Fatalf("DTO authors wrong: first=%q second=%q", first.AuthorUUID, second.AuthorUUID)
	}
	if first.ClientNonce != nonce || second.ClientNonce != nonce {
		t.Fatalf("DTO nonce must round-trip: first=%q second=%q", first.ClientNonce, second.ClientNonce)
	}

	eventBus.mu.Lock()
	broadcasts := append([]interface{}(nil), eventBus.payloads...)
	eventBus.mu.Unlock()
	if len(broadcasts) != 2 {
		t.Fatalf("broadcasts = %d, want 2 (cross-user nonce must not swallow a message)", len(broadcasts))
	}
	var sawAlice, sawBob bool
	for _, payload := range broadcasts {
		dto, ok := payload.(*MessageDTO)
		if !ok {
			t.Fatalf("broadcast payload = %T, want *MessageDTO", payload)
		}
		switch dto.AuthorUUID {
		case alice.UserUUID:
			sawAlice = true
		case bob.UserUUID:
			sawBob = true
		}
	}
	if !sawAlice || !sawBob {
		t.Fatalf("broadcasts must carry both authors, sawAlice=%v sawBob=%v", sawAlice, sawBob)
	}

	queue.mu.Lock()
	queued := len(queue.jobs)
	queue.mu.Unlock()
	if queued != 2 {
		t.Fatalf("queued jobs = %d, want 2", queued)
	}
	if n := countMessages(t, db); n != 2 {
		t.Fatalf("messages rows = %d, want 2 (both authors must persist)", n)
	}
	storedAlice, err := svc.msgRepo.GetByUUID(first.UUID)
	assertNoError(t, err)
	if storedAlice.AuthorUUID != alice.UserUUID || storedAlice.ClientNonce != nonce {
		t.Fatalf("alice row wrong: %+v", storedAlice)
	}
	storedBob, err := svc.msgRepo.GetByUUID(second.UUID)
	assertNoError(t, err)
	if storedBob.AuthorUUID != bob.UserUUID || storedBob.ClientNonce != nonce {
		t.Fatalf("bob row wrong: %+v", storedBob)
	}
}

// P2：client_nonce 受 DB varchar(64) 约束，入口必须拒绝超长值，避免
// MySQL 严格模式下直接 500。
func TestMessageService_Send_RejectsTooLongClientNonce(t *testing.T) {
	svc, _, roomUUID, _, _ := idempotencyEnv(t)
	nonce := strings.Repeat("n", MaxClientNonceRunes+1)
	_, err := svc.Send(roomUUID, testActorWithUUID("alice", "uuid-alice"), "hello", "", nonce, nil)
	assertErrorCode(t, err, pkg.INVALID_PARAMS)
}
