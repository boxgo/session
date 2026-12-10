# redis（`session.Store` 的 Redis 实现）

本目录为 **独立 Go module**：`github.com/boxgo/session/store/redis`，实现 `github.com/boxgo/session` 中的 `Store` 接口，依赖 [go-redis v9](https://github.com/redis/go-redis) 与主模块；按需 `import` 时才会把 Redis 相关依赖链进业务二进制。

完整会话语义（过期 / 删除 / `Refresh` / `Purge` 等）见仓库根目录 [README.md](../../README.md)。

## 安装

```bash
go get github.com/boxgo/session@latest
go get github.com/boxgo/session/store/redis@latest
```

要求 Go **1.19+**（以本目录 `go.mod` 为准）。

`require github.com/boxgo/session` 使用 **semver 或伪版本**（勿提交 `replace => ../..`）。固定版本时子模块 Git tag 为 **`store/redis/vX.Y.Z`**（与根目录 `vX.Y.Z` 不同）。**打 tag / Release** 见根目录 [README.md](../../README.md) 中「参与开发」。**升级主模块依赖版本** 见根 README 同章「升级 redis 子模块对主模块 session 的依赖」。

当前工作区的分桶功能依赖支持 `Manager.Create` 的核心模块。本地使用仓库的 `go.work` 联编两个模块。独立发布时先发布包含 ID 签发功能的核心版本，再更新本子模块的 `go.mod`。当前声明的核心模块 v0.1.4 会拒绝空 ID。

## 快速使用

```go
import (
    "github.com/boxgo/session"
    sessredis "github.com/boxgo/session/store/redis"
    "github.com/redis/go-redis/v9"
)

cli := redis.NewClient(&redis.Options{Addr: "127.0.0.1:6379"})
store := sessredis.NewRedisStore(cli, "myapp:session")
mgr := session.NewManager(store, session.WithMode(session.ModeMulti))
```

- `prefix`：键命名空间，**建议传入业务前缀**；若传空字符串，默认使用 `"session"`。
- 客户端类型为 `redis.UniversalClient`，单实例、Sentinel、Cluster 等均可。

## 编解码（JSON / Sonic / msgpack）

默认使用 **`encoding/json`**。高 QPS 场景可选用 **[Sonic](https://github.com/bytedance/sonic)**（与 JSON 相同的紧凑线格式，通常更快；需满足 sonic 对 Go 与 CPU 的要求），或 **msgpack**：

```go
store := sessredis.NewRedisStoreWithCodec(cli, "myapp:session", sessredis.SonicCodec())
// 或
store := sessredis.NewRedisStoreWithCodec(cli, "myapp:session", sessredis.MsgpackCodec())
```

JSON 和 Sonic 写入的会话以 `"v":1` 标记紧凑格式，解码时直接读取带类型的字段。现有无版本的短键 JSON、旧长键和 RFC3339 时间仍可读取。每条紧凑 JSON 的版本标记占 6 字节。Msgpack 沿用既有字段编码。

实现 `sessredis.Codec` 即可接入自定义序列化格式。

## Redis 键与索引（约定）

普通前缀下，Redis Cluster 和 Ring 按用户分成 64 个桶。例如前缀为 `app`、桶号为 12（十六进制 `0c`）时，使用以下键：

| 键 | 类型和用途 |
| --- | --- |
| `app:{session-bucket-12}:session:<ID>` | STRING，会话主记录，物理过期时间为 `DeletedAt`，向上取整到毫秒。 |
| `app:{session-bucket-12}:user:<userID>` | ZSET，按更新时间（秒）倒序列出会话，同一秒内按 ID 逆字典序排列。 |
| `app:{session-bucket-12}:deleted` | ZSET，保存本桶会话的删除期限，供 `Purge` 分批清理。 |

通过配套的核心模块调用 `mgr.Create(ctx, userID, ttl, deleteAfter, payload)` 即可签发新会话，或在 `mgr.Open` 的 ID 参数传空字符串。分桶 ID 形如 `s1.0c.<token>`，令牌来自 32 字节加密随机数；调用方应完整保存返回的 `Session.ID`。读、续期和删除从 ID 取桶号，按用户操作则根据用户 ID 定位桶。

封装 Redis Store 时，转发 `FormatSessionID` 支持新 ID 签发，转发 `ValidateSessionID` 保留底层对显式 ID 的校验规则。只暴露 `session.Store` 的装饰器使用基础操作时，Manager 对完整的 `s1` 分桶 ID 执行归属校验，发现跨桶会在撤销任何已有会话前返回 `ErrInvalidArgument`。

单实例、Sentinel 和带显式 hash tag 的命名空间沿用单组索引。Cluster 前缀形如 `app:{sessions}` 时，整个命名空间固定在一个槽。普通 Cluster 前缀采用新的分桶键布局。若 `app` 用于分桶，其子前缀 `app:{session-bucket-0}` 至 `app:{session-bucket-63}` 为内部保留前缀，给其他 Store 选择独立的命名空间。

## 一致性和并发

- **多会话创建**。`Create` 和传空 ID 的 `Open` 使用同槽 Lua 脚本。脚本先检查会话主键、目标用户索引和删除索引中的对应条目，再统一写入。命中脚本缓存时一次 `EVALSHA` 完成。节点首次执行或缓存清空后，客户端用 `EVAL` 加载并执行。ID 已被占用时返回 `session.ErrSessionIDConflict`，包括撤销后仍有索引等待清理的情况。如果 Redis 已提交而应答丢失，客户端重试同一 ID 时也可能收到此错误。
- **重开、续期和单会话登录**。显式 ID 的 `Open` 和 `Refresh` 使用条件事务。单会话登录同时监视用户索引，在事务内替换该用户的其他会话。并发冲突可返回 `redis.TxFailedErr`。
- **会话归属**。分桶模式拒绝与目标用户桶号不匹配的 ID。跨桶换绑时用新用户创建新会话并撤销旧会话，这两个调用分别提交。
- **聚合查询和清理**。`ListUsers` 和 `ListActiveUsers` 汇总各桶用户，`Purge` 清理各桶的到期索引。每批独立提交。中途失败时，`Manager.Purge` 同时返回已确认清理的 ID 和错误，并按监听设置发布这些 ID 对应的事件。
- **Redis Ring**。键使用桶 hash tag 路由到同一分片；节点离线期间的数据可用性取决于 Ring 的重分片行为。
- **事件**。Manager 在当前进程发布非阻塞通知。网络超时也可能发生在 Redis 提交成功之后。

## 本目录开发与测试

在 monorepo 根目录（含 `go.work`）下：

```bash
go test ./store/redis/...
```

仅在本子模块目录时：

```bash
cd store/redis
go test ./...
```
