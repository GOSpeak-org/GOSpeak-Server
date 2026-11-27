# Logger Module

统一日志封装，基于 `sirupsen/logrus`。

## 初始化

```go
// 启动时（config 加载后）
logger.Init(logger.OptionsFrom(cfg.LoggerOptions()))
logger.SetupGin()
```

## 用法

```go
logger.Info("plain")
logger.Infof("count=%d", n)
logger.WithComponent("Signal").Infof("client connected: %s", id)
logger.WithFields(logger.Fields{"room": room, "identity": id}).Warn("kick")
logger.WithError(err).Error("failed")
```

## 环境变量

| Variable | Default | Description |
|----------|---------|-------------|
| `LOG_LEVEL` | dev=`debug` / prod=`info` | `trace\|debug\|info\|warn\|error` |
| `LOG_FORMAT` | dev=`text` / prod=`json` | `text\|json` |
| `LOG_OUTPUT` | `stdout` | `stdout\|stderr\|file\|both` |
| `LOG_FILE` | `logs/app.log` | `file/both` 时路径 |
| `LOG_CALLER` | `false` | 是否打印调用方 |

## Gin

- 使用 `gin.New()` + `logger.GinRecovery()` + `logger.GinLogger()`
- 访问日志的 path 必须经 `RedactRequestTarget`/`RedactRawQuery`：只放行白名单 query，其余（`access_token`/`token`/`code`/`password`/`state` 等）值替换为 `***`。LiveKit 客户端以 `/livekit/rtc/validate?access_token=<JWT>` 连接，明文落盘会被 Promtail/Loki 采集。新增需要记录的可读参数时改 `redact.go` 的 `safeQueryParams` 并补 `redact_test.go`。
- 日志文件按 `0600` 创建（`openLogFile` 会顺带收紧历史 0644 文件）：日志含 token / IP / user_uuid。
- `SetupGin()` 会接管 `gin.DefaultWriter` / `DefaultErrorWriter`
- 标准库 `log` 经 `RedirectStdLog()` 转发到本模块（存量 `log.Printf` 无需立刻改完）

## 约定

- 业务日志优先 `WithComponent("模块名")`
- 生产默认 JSON，便于采集
- 不要在热路径刷 Debug 以外的超高频日志
