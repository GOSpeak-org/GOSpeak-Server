package bus

import (
	"fmt"
	"strconv"
	"time"

	"GOSpeak/internal/config"
)

// InitConfigFromAppConfig 把进程配置映射为 bus.Init 参数。
//
// 组合根只负责把进程配置交给总线包，不再拼装或解释任何 NATS 配置项；
// 更换总线实现时，配置映射与 Init 一起收敛在 bus 包内。
//
// StoreDir 必须来自 cfg.NATStoreDirPath()：漏传时内嵌 NATS 会退回 MkdirTemp
// 临时目录，JWT 签名密钥/黑名单/refresh-family 随重启丢失。
func InitConfigFromAppConfig(cfg *config.Config, deliverer Deliverer) (InitConfig, error) {
	timeout, err := time.ParseDuration(cfg.NATSConnectTimeout)
	if err != nil || timeout <= 0 {
		timeout = 2 * time.Second
	}

	embeddedPort := 0
	if cfg.NATSEmbeddedPort != "" {
		p, err := strconv.Atoi(cfg.NATSEmbeddedPort)
		if err != nil || p < 0 || p > 65535 {
			return InitConfig{}, fmt.Errorf("invalid NATS_EMBEDDED_PORT %q: must be 0..65535", cfg.NATSEmbeddedPort)
		}
		embeddedPort = p
	}

	return InitConfig{
		Prefix:         cfg.NATSSubjectPrefix,
		Name:           cfg.NATSName,
		ConnectTimeout: timeout,
		EmbeddedPort:   embeddedPort,
		StoreDir:       cfg.NATStoreDirPath(),
		Deliverer:      deliverer,
		WALPath:        cfg.NATSWALPath(),
	}, nil
}
