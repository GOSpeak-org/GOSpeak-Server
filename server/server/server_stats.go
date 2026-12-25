package server

import (
	"database/sql"
	"fmt"

	"GOSpeak/internal/authstate"
	"GOSpeak/internal/bus"
	"GOSpeak/internal/health"
	"GOSpeak/internal/metrics"

	"gorm.io/gorm"
)

// serverInfraStats 将 repository/bus 的统计能力适配为 health.InfraStats，
// 使采集器与 handler 不直接依赖基础设施包，也不再走 repository 的进程全局 DB 句柄。
type serverInfraStats struct {
	db       *gorm.DB
	eventBus bus.EventBus
}

func newServerInfraStats(db *gorm.DB, eventBus bus.EventBus) health.InfraStats {
	return serverInfraStats{db: db, eventBus: eventBus}
}

func (s serverInfraStats) DBStats() sql.DBStats {
	if s.db == nil {
		return sql.DBStats{}
	}
	sqlDB, err := s.db.DB()
	if err != nil {
		return sql.DBStats{}
	}
	return sqlDB.Stats()
}

func (s serverInfraStats) DBPing() error {
	if s.db == nil {
		return fmt.Errorf("db not initialized")
	}
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Ping()
}

func (s serverInfraStats) AuthStoreBackend() string {
	if name := authstate.BackendName(); name != "" {
		return name
	}
	return "none"
}

func (s serverInfraStats) BusStats() health.BusStats {
	st := bus.GetStats(s.eventBus)
	return health.BusStats{
		Mode:           st.Mode,
		Connected:      st.Connected,
		InstanceID:     st.InstanceID,
		DroppedPublish: st.DroppedPublish,
	}
}

// toMetricsSnapshot 将健康快照转换为 Prometheus 指标，适配逻辑留在组合根。
func toMetricsSnapshot(snap health.Snapshot) metrics.Snapshot {
	return metrics.Snapshot{
		CPUPercent:             snap.CPUPercent,
		HubRoomCount:           snap.HubRoomCount,
		HubParticipantCount:    snap.HubParticipantCount,
		HubOnlineUserCount:     snap.HubOnlineUserCount,
		WSClientDropped:        snap.WSClientDropped,
		DBConnected:            snap.DBConnected,
		DBInUse:                snap.DBInUse,
		DBIdle:                 snap.DBIdle,
		DBMaxOpen:              snap.DBMaxOpen,
		DBWaitCount:            snap.DBWaitCount,
		DBWaitDurationMs:       snap.DBWaitDurationMs,
		EventBusConnected:      snap.EventBusConnected,
		EventBusDroppedPublish: snap.EventBusDroppedPublish,
		DiskUsedMB:             snap.DiskUsedMB,
		DiskTotalMB:            snap.DiskTotalMB,
		DiskPercent:            snap.DiskPercent,
	}
}
