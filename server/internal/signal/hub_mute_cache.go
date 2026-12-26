package signal

import "time"

// muteCacheTTL 是发言/打字态读取禁言结果的最长陈旧窗口（去了安全边界，SFU 仍强制静音）。
const muteCacheTTL = 5 * time.Second

// 上限只需覆盖同时活跃的发言者；容量触顶时由 TTLCache 清理过期项并淘汰一条。
const maxMuteCacheEntries = 8192

func (h *Hub) muteCacheGet(identity string) (bool, bool) {
	if h.muteCache == nil {
		return false, false
	}
	return h.muteCache.Get(identity)
}

func (h *Hub) muteCacheSet(identity string, muted bool) {
	if h.muteCache == nil {
		return
	}
	h.muteCache.Set(identity, muted)
}
