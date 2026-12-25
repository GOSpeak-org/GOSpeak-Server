package bus

import (
	"log"
	"sync"
)

// Runtime 是一次总线初始化的完整结果：事件总线、底层连接以及依赖同一连接的
// 成员状态、认证状态和作业队列。组合根通过它使用与关闭总线能力，不直接接触
// 具体消息后端类型与连接细节；替换底层实现时只需调整 bus 包内的 Init/Runtime。
type Runtime struct {
	Bus EventBus
	// Conn 是底层连接句柄（当前实现为 *nats.Conn），仅作不透明诊断/测试用途；
	// 组合根不应依赖其具体类型，替代实现可以为 nil。
	Conn            any
	MembershipStore MembershipStore
	AuthStore       *AuthStore
	JobQueue        *JobQueue

	embedded  *EmbeddedServer
	closeOnce sync.Once
	closeErr  error
}

// SetRemoteHook 设置 peer 事件在本地投递后的回调。
// 若当前 EventBus 实现不支持远程事件回调则静默忽略。
func (r *Runtime) SetRemoteHook(hook func(event string, payload interface{})) {
	if r == nil || hook == nil || r.Bus == nil {
		return
	}
	if setter, ok := r.Bus.(interface {
		SetRemoteHook(func(event string, payload interface{}))
	}); ok {
		setter.SetRemoteHook(hook)
	}
}

// Close 关闭作业队列、各存储、事件总线以及内嵌服务端；可重复调用。
func (r *Runtime) Close() error {
	if r == nil {
		return nil
	}
	r.closeOnce.Do(func() {
		r.closeErr = r.closeComponents(true)
	})
	return r.closeErr
}

// closeCore 用于 Init 中途失败时释放已创建的事件总线与内嵌服务端。
func (r *Runtime) closeCore() {
	if r == nil {
		return
	}
	r.closeErr = r.closeComponents(false)
}

func (r *Runtime) closeComponents(includeStores bool) error {
	var firstErr error
	record := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if includeStores {
		if r.JobQueue != nil {
			record(r.JobQueue.Close())
		}
		if r.AuthStore != nil {
			record(r.AuthStore.Close())
		}
		if r.MembershipStore != nil {
			record(r.MembershipStore.Close())
		}
	}
	if r.Bus != nil {
		record(r.Bus.Close())
	}
	if r.embedded != nil {
		r.embedded.Shutdown()
		log.Printf("[EventBus] embedded nats stopped")
	}
	return firstErr
}
