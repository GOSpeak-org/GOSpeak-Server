package signal

import (
	"sort"

	"GOSpeak/internal/bus"
	"GOSpeak/internal/logger"
	"GOSpeak/internal/model"
	"GOSpeak/internal/protocol"

	"golang.org/x/sync/errgroup"
)

// getMergedRooms 合并 DB 持久化房间 + 内存活跃房间（并行查询）。
func (h *Hub) getMergedRooms(domainUUID string) []RoomInfo {
	return h.getMergedRoomsScoped(domainUUID, false)
}

func (h *Hub) getMergedPlatformRooms() []RoomInfo {
	return h.getMergedRoomsScoped("", true)
}

func (h *Hub) getMergedRoomsScoped(domainUUID string, platformOnly bool) []RoomInfo {
	var dbRooms map[string]RoomInfo
	var memRooms map[string]RoomInfo

	var eg errgroup.Group

	// goroutine 1: 从 DB 获取所有房间（最多 200 条）
	eg.Go(func() error {
		dbRooms = make(map[string]RoomInfo)
		if h.roomStore != nil {
			const roomListPageSize = 100
			for page := 1; page <= 2; page++ {
				rooms, total, err := h.roomStore.List(page, roomListPageSize, "", domainUUID)
				if err != nil {
					break
				}
				for _, r := range rooms {
					if platformOnly && r.DomainUUID != "" {
						continue
					}
					key := roomKey(r.DomainUUID, r.Name)
					dbRooms[key] = RoomInfo{
						ID:            r.ID,
						UUID:          r.UUID,
						Name:          r.Name,
						DomainUUID:    r.DomainUUID,
						HasPassword:   r.Password != "",
						Description:   r.Description,
						Limit:         r.Limit,
						AudioOnly:     r.AudioOnly,
						AllowAudience: r.AllowAudience,
						Type:          r.Type,
						Members:       []MemberInfo{},
						Count:         0,
						CreatedAt:     r.CreatedAt.UnixMilli(),
						CreatedBy:     r.CreatedBy,
						GroupUUID:     r.GroupUUID,
						SortOrder:     r.SortOrder,
					}
				}
				if len(rooms) < roomListPageSize || page*roomListPageSize >= int(total) {
					break
				}
			}
		}
		return nil
	})

	// goroutine 2: 读取内存活跃房间
	eg.Go(func() error {
		memRooms = make(map[string]RoomInfo)
		h.mu.RLock()
		for name := range h.rooms {
			if !roomKeyMatchesDomain(name, domainUUID) {
				continue
			}
			if platformOnly && !roomKeyIsPlatform(name) {
				continue
			}
			memRooms[name] = h.roomInfoLocked(name)
		}
		h.mu.RUnlock()
		// 无 KV 合并时在锁外补全成员资料/禁言；有 KV 时后续 GetRoomMembersMerged 已含该补全。
		if h.membershipStore == nil {
			for name, info := range memRooms {
				info.Members = h.enrichMembers(info.Members)
				info.Count = len(info.Members)
				memRooms[name] = info
			}
		}
		return nil
	})

	eg.Wait()

	// 合并：内存活跃数据覆盖 DB 数据，同时保留 DB 字段
	// 有 KV 时批量读取本地活跃房间的成员快照，避免每个房间一次独立 KV Get（N+1）。
	var localSnaps map[string]bus.RoomMembersSnapshot
	var snapErr error
	if h.membershipStore != nil {
		localKeys := make([]string, 0, len(memRooms))
		for name := range memRooms {
			localKeys = append(localKeys, name)
		}
		localSnaps, snapErr = h.localRoomSnapshots(localKeys)
		if snapErr != nil {
			logger.WithComponent("Signal").Infof("[Signal] batch local room snapshots: %v; falling back to local members", snapErr)
		}
	}
	for name, info := range memRooms {
		roomDomainUUID, _ := splitRoomKey(name)
		info.DomainUUID = roomDomainUUID
		if existing, ok := dbRooms[name]; ok {
			info.ID = existing.ID
			info.UUID = existing.UUID
			info.Description = existing.Description
			info.Limit = existing.Limit
			info.AudioOnly = existing.AudioOnly
			info.AllowAudience = existing.AllowAudience
			info.CreatedAt = existing.CreatedAt
			// 分组与排序只存在于 DB 记录：活跃房间必须沿用，否则一旦有人进房，
			// 房间会从分组里掉到未分组（进出房来回切才恢复）。
			info.GroupUUID = existing.GroupUUID
			info.SortOrder = existing.SortOrder
		}
		// 有 KV 时补齐其他实例成员，修正 Count；统一补全用户资料/禁言
		if h.membershipStore != nil {
			merged := h.mergeMemberSnapshot(name, localSnaps[name])
			info.Members = h.enrichMembers(merged)
			info.Count = len(merged)
		}
		dbRooms[name] = info
	}

	// KV 中仅远端存在的活跃房间也并入列表（跨实例可见）。
	// 批量读取成员快照，避免每个远端房间一次独立 KV Get（N+1）。
	if h.membershipStore != nil {
		ctx, cancel := kvTimeoutCtx()
		if names, err := h.membershipStore.ListRoomNames(ctx); err == nil {
			var remoteNames []string
			for _, name := range names {
				if name == "" {
					continue
				}
				if !roomKeyMatchesDomain(name, domainUUID) {
					continue
				}
				if platformOnly && !roomKeyIsPlatform(name) {
					continue
				}
				if _, ok := dbRooms[name]; ok {
					// already present; still refresh members/count from merge
					info := dbRooms[name]
					var merged []MemberInfo
					if snap, ok := localSnaps[name]; ok {
						// 本地活跃房间已经有批量快照，别再重复打一次 KV。
						merged = h.mergeMemberSnapshot(name, snap)
					} else {
						merged = h.GetRoomMembersMerged(name)
					}
					info.Members = h.enrichMembers(merged)
					info.Count = len(merged)
					dbRooms[name] = info
					continue
				}
				remoteNames = append(remoteNames, name)
			}

			snaps := make(map[string]bus.RoomMembersSnapshot, len(remoteNames))
			if bulk, ok := h.membershipStore.(bulkRoomMembersReader); ok {
				var batchErr error
				snaps, batchErr = bulk.GetRoomMembersBatch(ctx, remoteNames)
				if batchErr != nil {
					logger.WithComponent("Signal").Infof("[Signal] batch room members failed: %v", batchErr)
				}
			} else {
				for _, name := range remoteNames {
					if snap, getErr := h.membershipStore.GetRoomMembers(ctx, name); getErr == nil {
						snaps[name] = snap
					}
				}
			}
			// 一次性持有读锁快照全部房间信息，避免每个远端房间各取一次锁。
			h.mu.RLock()
			remoteInfos := make([]RoomInfo, len(remoteNames))
			for i, name := range remoteNames {
				remoteInfos[i] = h.roomInfoLocked(name)
			}
			h.mu.RUnlock()
			for i, name := range remoteNames {
				info := remoteInfos[i]
				if meta, metaErr := h.getRoomMeta(name); metaErr == nil && meta.Name != "" {
					if info.Name == "" {
						info.Name = meta.Name
					}
					if info.DomainUUID == "" {
						info.DomainUUID = meta.DomainUUID
					}
					if info.Description == "" {
						info.Description = meta.Description
					}
					if info.Limit == 0 {
						info.Limit = meta.Limit
					}
					if info.Type == "" {
						info.Type = meta.Type
					}
					info.HasPassword = meta.Password != ""
					if info.CreatedAt == 0 {
						info.CreatedAt = meta.CreatedAtMS
					}
				}
				if info.Name == "" {
					_, logicalName := splitRoomKey(name)
					info.Name = logicalName
				}
				merged := h.mergeMemberSnapshot(name, snaps[name])
				info.Members = h.enrichMembers(merged)
				info.Count = len(merged)
				dbRooms[name] = info
			}
			cancel()
		} else {
			cancel()
		}
	}

	result := make([]RoomInfo, 0, len(dbRooms))
	for _, r := range dbRooms {
		if domainUUID != "" && r.DomainUUID != domainUUID {
			continue
		}
		if platformOnly && r.DomainUUID != "" {
			continue
		}
		result = append(result, r)
	}
	_, groupOrder, ungroupedPos := h.layoutSummary(domainUUID)
	blockOf := func(r RoomInfo) int {
		if r.GroupUUID == "" {
			return ungroupedPos
		}
		if i, ok := groupOrder[r.GroupUUID]; ok {
			if i < ungroupedPos {
				return i
			}
			return i + 1
		}
		return len(groupOrder) + 1
	}
	sort.SliceStable(result, func(i, j int) bool {
		bi, bj := blockOf(result[i]), blockOf(result[j])
		if bi != bj {
			return bi < bj
		}
		if result[i].SortOrder != result[j].SortOrder {
			return result[i].SortOrder < result[j].SortOrder
		}
		if result[i].CreatedAt != result[j].CreatedAt {
			return result[i].CreatedAt < result[j].CreatedAt
		}
		return result[i].ID < result[j].ID
	})
	return result
}

// layoutSummary 读取域级分组布局摘要，供房间排序与前端渲染分组标题。
func (h *Hub) layoutSummary(domainUUID string) (protocol.RoomListLayoutPayload, map[string]int, int) {
	var groups []model.DomainRoomGroup
	var layout model.DomainRoomLayout
	if h.layoutStore != nil && domainUUID != "" {
		var err error
		groups, err = h.layoutStore.Groups(domainUUID)
		if err != nil {
			logger.WithComponent("Signal").Infof("[Signal] room layout groups for %s: %v", domainUUID, err)
		}
		layout, err = h.layoutStore.Layout(domainUUID)
		if err != nil {
			logger.WithComponent("Signal").Infof("[Signal] room layout for %s: %v", domainUUID, err)
		}
	}
	summary := protocol.RoomListLayoutPayload{
		Groups:            make([]protocol.RoomListGroupPayload, 0, len(groups)),
		UngroupedPosition: layout.UngroupedPosition,
	}
	groupOrder := make(map[string]int, len(groups))
	for i, g := range groups {
		groupOrder[g.UUID] = i
		summary.Groups = append(summary.Groups, protocol.RoomListGroupPayload{
			UUID: g.UUID, Name: g.Name, SortOrder: g.SortOrder,
		})
	}
	return summary, groupOrder, layout.UngroupedPosition
}

// localRoomSnapshots 批量读取本地活跃房间的成员快照；后端支持批量时一次读取，
// 否则回退逐个 GetRoomMembers（失败项静默跳过，由调用方回退本地成员）。
func (h *Hub) localRoomSnapshots(localKeys []string) (map[string]bus.RoomMembersSnapshot, error) {
	if len(localKeys) == 0 || h.membershipStore == nil {
		return map[string]bus.RoomMembersSnapshot{}, nil
	}
	ctx, cancel := kvTimeoutCtx()
	defer cancel()
	if batch, ok := h.membershipStore.(bulkRoomMembersReader); ok {
		return batch.GetRoomMembersBatch(ctx, localKeys)
	}
	out := make(map[string]bus.RoomMembersSnapshot, len(localKeys))
	for _, key := range localKeys {
		if snap, err := h.membershipStore.GetRoomMembers(ctx, key); err == nil {
			out[key] = snap
		}
	}
	return out, nil
}

// ─── 公共方法 ───

// HubStats 信令面实时统计，用于监控面板。

// broadcastRoomList 向全员推送最新房间列表。
// 事件名必须是 room:list:result（与 OnRoomList 一致）；room:list 是客户端请求事件，前端不监听。
func (h *Hub) broadcastRoomList(domainUUID string) {
	if h.fanout == nil {
		return
	}
	var rooms []RoomInfo
	if domainUUID == "" {
		rooms = h.getMergedPlatformRooms()
	} else {
		rooms = h.getMergedRooms(domainUUID)
	}
	summary, _, _ := h.layoutSummary(domainUUID)
	h.fanout.BroadcastToRoom(domainRoomKey(domainUUID), EventRoomListResult, protocol.RoomListResultPayload{
		Rooms:  rooms,
		Count:  len(rooms),
		Layout: summary,
	})
}

// BroadcastRoomList 供 HTTP 房间变更处理器触发 Domain 房间列表广播。
func (h *Hub) BroadcastRoomList(domainUUID string) {
	h.broadcastRoomList(domainUUID)
}

func (h *Hub) broadcastRoomListKnownDomains() {
	h.mu.RLock()
	seen := make(map[string]struct{}, len(h.clientDomains))
	for _, domainUUID := range h.clientDomains {
		seen[domainUUID] = struct{}{}
	}
	h.mu.RUnlock()

	for domainUUID := range seen {
		h.broadcastRoomList(domainUUID)
	}
}

// CheckRoomLimit 检查房间是否已满，返回 (已满, 限制人数, 当前人数, 错误)
