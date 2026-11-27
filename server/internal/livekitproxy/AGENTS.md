# livekitproxy 模块

把浏览器的 LiveKit 信令请求同源反代到 `LIVEKIT_HOST`，避免暴露容器内地址与跨域。

## API

- `NewHandler(resolve Resolver) http.Handler`：`Resolver` 返回当前 LiveKit 地址。
- `Cached(resolve, ttl) Resolver`：带 TTL 缓存，避免每请求解析配置。
- `ServerURLForRequest(r)`：推导下发给浏览器的同源地址（`/livekit`）。
- `PathPrefix = "/livekit"`。

## 安全模型（重要）

**路径**：`allowedPrefixes` **只放行 `/livekit/rtc/`**，其余路径（admin twirp、`/debug/pprof`、`/whip` 等）一律 404 —— 防止把 LiveKit 管理面顺带暴露到公网。**放宽这个白名单等于开放管理 API**。

光对原始路径做前缀匹配不够：转发时会剥掉 `/livekit` 前缀，`/livekit/rtc/../twirp/...`
在后端 `path.Clean` 后落在管理面上。`normalizeProxyPath` 因此先拒绝任何含 `..`/`.` 段的请求
（含 `%2e%2e`、`..%2f` 解码后的形态），再 `path.Clean`，最后对规范化结果重新匹配白名单；
转发用的是同一份规范化路径，不存在「校验一份、转发另一份」。

**转发头**：只有直接对端落在可信代理网段（环境变量 `TRUSTED_PROXIES`，与 `gin.go` 的
`SetTrustedProxies` 同源；为空时只信任 `127.0.0.1`/`::1`）时才采信 `X-Forwarded-Proto` 与
`X-Forwarded-Host`。直连应用端口的外部客户端可以随意伪造这两个头，无条件采信会把下发的
`wss` 地址指向外部主机，让浏览器把 LiveKit JWT 交给攻击者。`X-Forwarded-Host` 还要过 Host 白名单
（`GOSPEAK_TRUSTED_HOSTS`，否则取 `CORS_ORIGIN`/`WS_ALLOWED_ORIGINS` 的主机名；支持 `*.example.com`），
命中不了就退回请求自身的 `Host`。

## 行为

- `parseTarget` 把 `ws/http` 归一为 `http`、`wss/https` 归一为 `https`；非法或空 → 502。
- 转发时剥掉 `/livekit` 前缀；WebSocket 升级交给 `httputil.ReverseProxy` 处理。
- `ServerURLForRequest` 在可信代理下才采用 `X-Forwarded-Host`/`X-Forwarded-Proto`（反代或桌面回环
  代理改写 Host 时仍能拿到用户实际地址）；无网络对端（进程内 / unix socket）视为可信。

## 约束

- 不要把 `LIVEKIT_HOST`（容器内地址）直接下发给浏览器；浏览器用 `LIVEKIT_PUBLIC_URL` 或同源 `/livekit`。
- 新增可转发路径必须评估暴露面，并补 `proxy_test.go` 用例。
