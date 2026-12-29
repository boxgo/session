# session

[![CI](https://github.com/boxgo/session/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/boxgo/session/actions/workflows/ci.yml?query=branch%3Amain)
[![Go Reference](https://pkg.go.dev/badge/github.com/boxgo/session.svg)](https://pkg.go.dev/github.com/boxgo/session)
[![Go](https://img.shields.io/github/go-mod/go-version/boxgo/session?filename=go.mod&logo=go)](https://github.com/boxgo/session/blob/main/go.mod)
[![Release](https://img.shields.io/github/v/release/boxgo/session?logo=github)](https://github.com/boxgo/session/releases)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

高性能用户会话模块（Go 包名 **`session`**，模块路径 `github.com/boxgo/session`），支持以下能力：

- 单会话 / 多会话模式
- 过期时间（`ExpiresAt`）与删除时间（`DeletedAt`）双生命周期
- 已过期但未删除会话可 `Refresh` 恢复生效
- 可立即逻辑过期并保留可恢复期限
- 会话变动事件监听（创建、刷新、过期、删除、替换、清理）
- 事件监听支持开关（默认关闭）
- 通过 `session.Store` 使用内存、Redis 或自定义存储后端
- 用户维度会话管理（查询、删除、批量删除）

## 安装

### 环境要求

- Go **1.19** 或更高版本

### 作为依赖引入

使用 Redis 时，在业务模块中安装核心模块和 Redis 子模块。

```bash
go get github.com/boxgo/session@latest github.com/boxgo/session/store/redis@latest
```

使用内存后端或自行实现 `session.Store` 时，只需安装核心模块 `github.com/boxgo/session`。

## 核心概念

- `ExpiresAt`：会话过期时间，过期后不再是活跃会话
- `DeletedAt`：会话删除时间，达到该时间后会话视为删除态，不能刷新
- `Purge`：物理清理 `DeletedAt <= now` 的会话，释放存储空间

> 语义说明：过期和删除是独立状态。会话可以“过期但未删除”，此时可调用 `Refresh(ctx, id, ttl, deleteAfter)` 重新生效：`ttl`、`deleteAfter` 与 `Open` 含义相同，会从**当前时间**重算 `ExpiresAt` 与 `DeletedAt`（`deleteAfter <= 0` 时 `DeletedAt` 置空）。`Expire(ctx, id, deleteAfter)` 会立刻把 `ExpiresAt` 设为当前时间，并按同样规则保留可恢复期限。若已到删除时间，则 `Refresh` 和 `Expire` 返回 `ErrSessionDeleted`。

## 快速开始

内存后端随核心模块提供，会话数据保存在当前进程中。可将同一个 Store 注入需要共享会话的 Manager。

```go
import (
    "github.com/boxgo/session"
    "github.com/boxgo/session/store/memory"
)

func newManager() *session.Manager {
    return session.NewManager(memory.NewMemoryStore())
}
```

以下示例连接本机 Redis，创建一个会话并输出会话 ID。

```go
package main

import (
    "context"
    "fmt"
    "log"
    "time"

    "github.com/boxgo/session"
    sessredis "github.com/boxgo/session/store/redis"
    "github.com/redis/go-redis/v9"
)

func main() {
    client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:6379"})
    defer client.Close()

    store := sessredis.NewRedisStore(client, "myapp:session")
    mgr := session.NewManager(store, session.WithMode(session.ModeSingle))
    sess, err := mgr.Create(context.Background(), "user-1",
        30*time.Minute, 24*time.Hour, map[string]string{"device": "ios"})
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println(sess.ID)
}
```

## 事件监听

```go
mgr := session.NewManager(
    store,
    session.WithEventEnabled(true),
)

_, ch, cancel := mgr.Subscribe(128)
defer cancel()

go func() {
    for evt := range ch {
        // evt.Type: EventCreated / EventRefreshed / EventExpired / EventDeleted / EventReplaced / EventPurged
    }
}()
```

## API 概览

新建会话用 `mgr.Create`，保存返回的 `Session.ID`，之后用这个 ID 查询、续期或撤销单条会话。按用户查询或撤销时传 `userID`。以下方法均属于 `session.Manager`。

| 操作 | 调用 | 返回值和行为 |
| --- | --- | --- |
| 创建 | `Create(ctx, userID, ttl, deleteAfter, payload)` | 返回 `(*Session, error)`，由库签发新 ID。单会话模式会撤销该用户的其他会话。 |
| 打开 | `Open(ctx, userID, sessionID, ttl, deleteAfter, payload)` | 返回 `(*Session, error)`。传入 ID 可创建或更新指定会话，传空 ID 等同于 `Create`。 |
| 续期 | `Refresh(ctx, sessionID, ttl, deleteAfter)` | 返回更新后的 `(*Session, error)`。即使会话已过期，只要尚未被撤销且未到删除期限，就可以恢复活跃。 |
| 立即过期 | `Expire(ctx, sessionID, deleteAfter)` | 返回 `error`。立刻使会话失去活跃状态，并按 `deleteAfter` 保留可刷新期限。 |
| 查单条 | `Get(ctx, sessionID, activeOnly)` | 返回 `(*Session, error)`。查无记录或被活跃状态过滤时返回 `ErrSessionNotFound`。 |
| 按用户查询 | `ListByUser(ctx, userID, activeOnly)` | 返回 `([]*Session, error)`。没有符合条件的会话时返回空列表。 |
| 列出活跃用户 | `ListActiveUsers(ctx)` | 返回 `([]string, error)`，每个用户至少有一条活跃会话。 |
| 撤销 | `Delete(ctx, sessionID)` / `DeleteByUser(ctx, userID)` | 返回 `error`。立即撤销单条会话或指定用户的全部会话。 |
| 清理 | `Purge(ctx)` | 返回 `([]string, error)`，其中包含已确认清理的会话 ID。部分批次失败时，已清理的 ID 会随错误一起返回。 |
| 订阅事件 | `Subscribe(buffer)` | 返回监听器 ID、事件通道和取消函数。先通过 `WithEventEnabled(true)` 启用事件，再按需订阅。参见[事件监听](#事件监听)。 |

- **时间参数**。`ttl` 必须大于 0，决定会话何时失去活跃状态。`deleteAfter` 决定会话何时进入删除状态，传 0 或负值表示不设删除期限。创建、打开、续期和立即过期都从当前时间计算截止时间。`Expire` 不接收 `ttl`，它把过期时间设为当前时间。
- **活跃状态**。`activeOnly=true` 过滤已过期或已删除的会话。`false` 可读取仍保存在后端的历史记录。
- **Redis 分桶**。请完整保存库返回的 ID。跨桶更换会话所属用户时，为新用户签发新 ID。Redis 多会话创建在脚本缓存命中时只需一次网络往返。键布局、冲突处理及 Store 装饰器的转发方法见[Redis 后端说明](store/redis/README.md#redis-键与索引约定)。

## 导出函数速查（名称 + 用法）

- `NewManager(store, opts...)`：创建会话管理器，默认多会话、事件关闭
- `Create(ctx, userID, ttl, deleteAfter, payload)` 签发新的会话 ID 并保存会话。现有 `Open` 方法传空 ID 也会签发新 ID。
- `Refresh(ctx, sessionID, ttl, deleteAfter)`：从未删除会话刷新；`ttl`、`deleteAfter` 与 `Open` 一致，从当前时刻重算 `ExpiresAt` 与 `DeletedAt`
- `Expire(ctx, sessionID, deleteAfter)`：立即逻辑过期，并按 `deleteAfter` 保留可恢复期限
- `WithMode(ModeSingle|ModeMulti)`：配置单会话或多会话模式
- `WithEventEnabled(bool)`：开启/关闭事件监听能力（默认 `false`）
- `WithNowFunc(fn)`：注入时钟函数（测试场景常用）
- `Subscribe(buffer)`：订阅会话变动事件，返回 `(listenerID, ch, cancel)`
- `ListenerCount()`：查看当前监听器数量（事件关闭时恒为 `0`）

**子包 `github.com/boxgo/session/store/redis`**

- `NewRedisStore(redisClient, prefix)`：Redis `Store` 实现（建议传业务前缀）
- `NewRedisStoreWithCodec(redisClient, prefix, codec)`：指定编解码器
- `JSONCodec()` / `SonicCodec()` / `MsgpackCodec()`：内置编解码器（Sonic 为可选高性能 JSON）
- `Codec`：自定义序列化时可实现该接口

## 导出类型速查（名称 + 用法）

- `Session`：会话实体，核心字段包含 `ID`、`UserID`、`ExpiresAt`、`DeletedAt`
- `SessionMode`：会话模式枚举，`ModeSingle`（单会话）/`ModeMulti`（多会话）
- `EventType`：事件类型枚举，`EventCreated` / `EventRefreshed` / `EventExpired` / `EventDeleted` / `EventReplaced` / `EventPurged`
- `SessionEvent`：事件结构体，包含事件类型、用户、会话ID、时间与可选会话快照
- `Store`：存储后端接口，可自行实现并注入到 `NewManager`
- `Option`：管理器配置函数类型，通过 `opts...` 传入 `NewManager`

使用 msgpack 编码 Redis 会话：

```go
redisStore := sessredis.NewRedisStoreWithCodec(
    client,
    "myapp:session",
    sessredis.MsgpackCodec(),
)
mgr := session.NewManager(redisStore)
```

## 性能设计

- 内存后端用会话 ID 和用户 ID 建立索引。`Get` 在释放读锁后复制快照，`Purge` 从最小堆取出到达删除时间的会话，续期时更新同一条堆记录。
- `store/redis`（Redis）后端：
  - 混合清理方案：`sessionKey` 到 `DeletedAt` 自动过期 + 删除索引驱动用户索引清理
  - 会话对象（JSON/msgpack）+ 用户索引 ZSet + 删除索引 ZSet
  - 批量查询按页读取，会话写入和清理使用条件更新保护当前归属
- 事件分发：
  - 非阻塞投递（慢消费者不拖累主流程）

## 性能基准

### 2026-12-29 新旧版本对照

2026-12-29 15:11–15:22（UTC+8），在 Ubuntu 20.04.1 x86-64 虚机上运行（Intel Xeon Cascade Lake、8 vCPU、约 16 GiB 内存、Go 1.24.4、`GOMAXPROCS=8`）。Redis 为 3 主 3 从集群，网络访问主节点，默认 JSON 编码，64 个用户桶。旧版本是 `89581c4`，新版本加入了同用户 Batch、`Preload` 和 Cluster 重试约束。两边用同一份 [压测程序](store/redis/cmd/sessionbench) 负载，按旧、新交替各 3 轮。这一时段 Redis 和内存后端的绝对吞吐都低于同日上午；下表只保留本轮最新完整三轮数据。

32 个工作协程以多会话模式逐档写入 1,000、10,000、100,000 个用户。每用户 5 条会话，Payload 为空，事件关闭，有效期 24 小时，删除期限 48 小时。每档先 `Open`，再抽样 `Get`、`Refresh`、`ListByUser`。每轮 500,000 次创建和 41,000 次抽样调用。`Get` 和 `Refresh` 每档各 5,000 次，`ListByUser` 每档分别取样 1,000、5,000、5,000 个用户。Redis 每轮独立前缀，结束时清理 600,064 个键，剩余 0。下表取三轮中位数。吞吐量是成功调用数除以该阶段并发执行的墙钟时间。三轮均为零错误。

现有单条接口的 Redis 实现相对 `89581c4` 没有改写入路径。最大档 Redis `Open` 三轮原始值：旧版 11,476、8,930、9,291 次/秒，新版 7,740、7,964、8,010 次/秒。同一下午稍后把顺序改成先新后旧，最大档 `Open` 分别为 12,640 和 13,246 次/秒。同日下午内 Redis `Open` 在约 7,700 到 13,200 次/秒之间摆动。

| 累计用户 / 会话 | 后端 | 版本 | Open | Get | Refresh | ListByUser |
| ---: | --- | --- | ---: | ---: | ---: | ---: |
| 1,000 / 5,000 | Redis | 旧 | 7,048 | 8,380 | 2,305 | 3,668 |
| 1,000 / 5,000 | Redis | 新 | 6,994 | 9,737 | 1,839 | 3,575 |
| 1,000 / 5,000 | 内存 | 旧 | 199,856 | 1,172,344 | 299,336 | 538,706 |
| 1,000 / 5,000 | 内存 | 新 | 194,242 | 2,558,550 | 319,322 | 329,127 |
| 10,000 / 50,000 | Redis | 旧 | 9,462 | 13,443 | 3,131 | 5,413 |
| 10,000 / 50,000 | Redis | 新 | 7,624 | 9,128 | 2,227 | 4,005 |
| 10,000 / 50,000 | 内存 | 旧 | 211,154 | 2,665,092 | 240,129 | 357,363 |
| 10,000 / 50,000 | 内存 | 新 | 217,828 | 2,202,655 | 256,726 | 514,134 |
| 100,000 / 500,000 | Redis | 旧 | 9,291 | 13,990 | 3,539 | 5,207 |
| 100,000 / 500,000 | Redis | 新 | 7,964 | 9,906 | 2,343 | 4,919 |
| 100,000 / 500,000 | 内存 | 旧 | 199,267 | 1,260,119 | 226,635 | 961,416 |
| 100,000 / 500,000 | 内存 | 新 | 187,285 | 1,196,341 | 206,270 | 491,508 |

内存 `Get` 和 `ListByUser` 的 5,000 次调用每轮只持续数毫秒，中位数容易受调度影响。

最大档单次调用延迟：

| 操作 | Redis 旧 P50 / P95 / P99（ms） | Redis 新 P50 / P95 / P99（ms） | 内存旧 P50 / P95 / P99（µs） | 内存新 P50 / P95 / P99（µs） |
| --- | ---: | ---: | ---: | ---: |
| Open | 1.91 / 10.69 / 17.65 | 2.19 / 12.21 / 19.54 | 3.06 / 32.24 / 2,399.30 | 3.01 / 15.90 / 2,407.28 |
| Get | 1.54 / 7.21 / 15.08 | 1.76 / 11.08 / 19.59 | 1.82 / 2.92 / 9.50 | 1.86 / 2.95 / 8.90 |
| Refresh | 7.08 / 17.57 / 24.94 | 10.64 / 32.03 / 44.16 | 3.62 / 1,015.15 / 2,110.43 | 3.59 / 11.96 / 1,315.04 |
| ListByUser | 4.02 / 14.85 / 20.76 | 4.49 / 18.00 / 25.72 | 4.49 / 6.63 / 19.27 | 4.61 / 7.02 / 28.77 |

Redis 创建阶段三个主节点合计 CPU（毫秒 / 千次创建）：1,000 用户档旧 / 新为 102.7 / 104.7，10,000 用户档为 82.1 / 83.0，100,000 用户档为 79.5 / 80.9。采样包含集群上的其他流量。

50 万条会话结束时，Redis 客户端 Go 堆 / RSS 旧版为 39.8 / 95.4 MiB，新版为 39.8 / 100.2 MiB；三个主节点合计较起点增量旧版 329.6 MiB、新版 329.1 MiB。内存后端 Go 堆 / RSS 旧版 190.8 / 253.4 MiB，新版 190.8 / 253.2 MiB。

同用户 Batch 只在新版本上测量。Cluster 客户端关闭自动重试和重定向。32 并发，每轮 8,000 次。一次调用同时写两个前缀下的同一用户：先创建凭证会话，再创建带凭证 ID 的账号会话。对照是连续两次 `Manager` 调用。随后对已有记录做一次 `Get` 加一次 `Refresh`；`Preload` 路径先批量预读这两条记录，再在 Batch 内 `Get` 和 `Refresh`。三轮均为零错误。

| 调用 | 吞吐中位数（次/秒） | 三轮原始值 | P50 / P95 / P99（ms） |
| --- | ---: | --- | ---: |
| 连续 Create + Create | 4,777 | 4,104、4,900、4,777 | 4.41 / 17.23 / 25.36 |
| Batch 内两次 Create | 7,120 | 6,856、7,120、8,352 | 2.76 / 12.45 / 17.63 |
| 连续 Get + Refresh | 2,380 | 2,474、2,380、1,364 | 10.81 / 27.73 / 37.51 |
| Batch 内 Get + Refresh | 3,150 | 4,821、3,150、2,645 | 7.34 / 21.41 / 29.49 |
| Batch 内 Preload 后 Get + Refresh | 4,949 | 6,743、4,949、3,707 | 4.27 / 16.04 / 23.03 |

Batch 把同用户的两次写入收成一次提交，创建组合的中位吞吐约为连续调用的 1.49 倍，读取后续期约为 1.32 倍。先 `Preload` 再读取续期约为连续调用的 2.08 倍。

#### 复现

从仓库根目录通过 `go.work` 联编两个 Go 模块，交叉编译后复制到 Linux 压测机。

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o sessionbench ./store/redis/cmd/sessionbench
```

在压测机上设置逗号分隔的 `REDIS_ADDRS`，使用 Bash 执行。压测程序会检查测试前缀为空、监控各主节点容量和驱逐计数，结束时清理本轮数据。`-codec` 可选 `json`（默认）、`sonic` 或 `msgpack`。

```bash
export GOMAXPROCS=8
args=(-workers 32 -samples 5000 -users 1000,10000,100000)
read -rsp 'Redis password: ' bench_password && echo
for trial in 1 2 3; do
    prefix="sessionbench-$(openssl rand -hex 8)"
    printf '%s\n' "$bench_password" | ./sessionbench -backend redis -codec json "${args[@]}" \
        -addrs "${REDIS_ADDRS:?set REDIS_ADDRS first}" -prefix "$prefix" || exit 1
done
for trial in 1 2 3; do ./sessionbench -backend memory "${args[@]}" || exit 1; done
unset bench_password
```

## 测试

```bash
go test . -count=1
go test ./store/memory -count=1
go test ./store/redis/... -count=1
go test . -bench . -benchmem -run '^$'
go test ./store/redis/... -bench . -benchmem -run '^$'
```

CI（[`.github/workflows/ci.yml`](.github/workflows/ci.yml)）在 **Go 1.19 / 1.21 / 1.23 / stable** 上跑单元测试（`fail-fast: false`）。单元测试通过后，用当前 stable Go 跑完整 benchmark，并生成报告：

- Redis 基准使用本机 `redis-server`，Batch 基准走独立 Unix socket
- 默认 `-count=5 -benchtime=300ms`，报告取中位数
- 另外在本机 3 主 Redis Cluster 上跑一轮 `sessionbench`，档位为 1,000 / 10,000 / 100,000 用户，每用户 5 条会话
- 同一套 Cluster 上再跑一轮 Batch 对照：连续 `Create + Create` / `Get + Refresh` 对比 Batch 与 Preload，默认 32 并发、每阶段 8,000 次
- 结果写入 Actions 的 Job Summary，并上传 `benchmark-report` 产物
- Pull Request 会再跑一遍基线提交的 microbenchmark、`sessionbench` 和 Batch 对照，用 `benchstat` 对照，并更新同一条 PR 评论

本地复现报告：

```bash
export SESSION_BENCH_REDIS_SERVER="$(command -v redis-server)"
redis-server --port 0 --unixsocket /tmp/session-batch.sock --unixsocketperm 700 --save "" --appendonly no --daemonize yes
export SESSION_BATCH_TEST_SOCKET=/tmp/session-batch.sock
bash scripts/ci-benchmark.sh "$PWD" /tmp/bench-head.txt
bash scripts/ci-redis-cluster.sh start /tmp/session-ci-cluster
bash scripts/ci-sessionbench.sh "$PWD" /tmp/sessionbench-head.jsonl /tmp/session-ci-cluster
bash scripts/ci-batchbench.sh "$PWD" /tmp/batchbench-head.jsonl /tmp/session-ci-cluster
python3 scripts/bench_report.py --head /tmp/bench-head.txt --sessionbench /tmp/sessionbench-head.jsonl --batchbench /tmp/batchbench-head.jsonl --out /tmp/benchmark-report.md --count 5 --benchtime 300ms
bash scripts/ci-redis-cluster.sh stop /tmp/session-ci-cluster
```

## 参与开发

本仓库为 **多模块 monorepo**（根目录模块 + `store/redis`），根目录已配置 `go.work`。克隆后在**仓库根目录**构建或测试即可：

```bash
git clone https://github.com/boxgo/session.git
cd session
go test ./... ./store/redis/...
```

若只改 Redis 子模块，也可 `cd store/redis` 后在该目录单独执行 `go test`。

### 发版与 tag（自动化）

同一提交需两个 Git tag 才能分别解析两个 module：根模块为 `vX.Y.Z`，Redis 子模块为 `store/redis/vX.Y.Z`（`go get github.com/boxgo/session/store/redis@vX.Y.Z` 依赖后者，勿仅用根目录 `vX.Y.Z`）。

- **GitHub**：打开仓库 **Actions** → **Tag release** → **Run workflow**，填写版本如 `0.1.0`，工作流会在当前默认分支 HEAD 上创建并推送 `v0.1.0` 与 `store/redis/v0.1.0`，并**自动创建**以 `v0.1.0` 为 tag 的 **GitHub Release**（含两个 module 的 `go get` 说明；定义见 [.github/workflows/tag-release.yml](.github/workflows/tag-release.yml)）。
- **本地**：在目标 commit 上执行 `bash scripts/tag-release.sh 0.1.0`，再按脚本提示 `git push origin …`。

发版后可将 `store/redis/go.mod` 里对主模块的 `require` 升为对应 `v0.1.0`（与根模块 tag 一致），再打一版子模块 tag 或沿用同一次双 tag 流程。

### 升级 redis 子模块对主模块 `session` 的依赖

`store/redis/go.mod` 里的 `require github.com/boxgo/session …` 必须指向**已在网络上可解析**的版本（**semver tag** 如 `v0.2.0`，或**伪版本**）。**不要**把 `replace github.com/boxgo/session => ../..` 提交进仓库。

**稳妥流程（推荐，两次提交）：**

1. 主模块改完 → 提交 → 打并推送根 tag **`v0.2.0`**（先有主模块版本，代理才能拉到）。
2. 在 `store/redis` 目录：
   ```bash
   cd store/redis
   go get github.com/boxgo/session@v0.2.0
   go mod tidy
   go test ./...
   ```
3. 提交 `store/redis/go.mod`、`go.sum`，根目录再 `go test ./...`。
4. 打并推送 **`store/redis/v0.2.0`**（或再跑 **Tag release**，版本号与本次子模块发版一致）。

**同一提交上打双 tag 时：** 该提交里的 `store/redis` 必须已 `require` 到**即将推送的**主模块版本；注意在 tag 未推送前，`cd store/redis && go mod tidy` 可能拉不到 `v0.2.0`，可先在根目录用 **`go.work`** 做 `go test ./...`，tag 推送后再进 `store/redis` tidy。

**本地开发、主模块还没 tag：** 依赖根目录 **`go.work`** 即可联编；若只在 `store/redis` 下跑测试，可**临时**、**不提交**地在 `go.mod` 加 `replace => ../..`。

**仅 bump 依赖、无 redis 代码变更：** 同样 `go get github.com/boxgo/session@vX.Y.Z` + `go mod tidy`，再发一版 `store/redis/v…`。

## 同用户 Batch（预览）

多个多会话 Manager 可以在一次回调中读写同一用户的记录。下面的两个 Manager 使用不同前缀和同一个 Redis 客户端。也可使用两个独立的 MemoryStore。

### Redis 接入

使用专用客户端，避免 Redis 在写入成功但响应丢失后重放脚本，导致提交结果被误判为冲突。以下为 go-redis v9.7.3 构造参数，设置 0 会启用默认值。

| 客户端 | 构造参数 |
|---|---|
| Client | `MaxRetries: -1` |
| Ring | `MaxRetries: -1` |
| ClusterClient | `MaxRetries: -1, MaxRedirects: -1` |

`NewGroup` 校验客户端配置。开启自动重试、未关闭 Cluster 重定向或传入无法识别的客户端包装器时，返回可用 `errors.Is(err, session.ErrBatchUnsupported)` 判断的错误。库不会修改共享客户端。普通 Manager 无此要求。自定义节点工厂、Hook 和代理也必须保证不重放命令，库无法检查它们的内部行为。

关闭 Cluster 重定向后，客户端不会自动跟随 MOVED 和 ASK。拓扑变更时可能收到错误，提交阶段按结果未知处理。脚本缓存未命中时仍允许从 EVALSHA 回退到 EVAL，首次命令此时未执行脚本。

### 首次登录

```go
func signIn(ctx context.Context, group *session.Group, accounts, credentials *session.Manager,
    userID string, encrypted map[string]string) (string, string, error) {
    var accountID, ticketID string
    err := group.Batch(ctx, userID, func(tx *session.Batch) error {
        cred, err := tx.Create(credentials, time.Hour, 24*time.Hour, encrypted)
        if err != nil {
            return err
        }
        account, err := tx.Create(accounts, time.Hour, time.Hour,
            map[string]string{"ticket": cred.ID})
        if err != nil {
            return err
        }
        accountID, ticketID = account.ID, cred.ID
        return nil
    })
    if err != nil {
        return "", "", err
    }
    return accountID, ticketID, nil
}
```

使用 `group, err := session.NewGroup(accounts, credentials)` 初始化并检查错误。首次创建用 Create，成功后保存返回的两个完整 Session ID。分桶模式下，Open 只传同一用户所属桶的有效 Session ID，不能用业务账号代替。显式 Open 可以重建已删除的 ID。

已知两个 ID 时，可在回调开始时批量预读并续期。

```go
err := group.Batch(ctx, userID, func(tx *session.Batch) error {
    if err := tx.Preload(session.Ref(accounts, accountID), session.Ref(credentials, ticketID)); err != nil {
        return err
    }
    if err := tx.Refresh(accounts, accountID, time.Hour, time.Hour); err != nil {
        return err
    }
    return tx.Refresh(credentials, ticketID, time.Hour, 24*time.Hour)
})
```

Preload 对未读取的记录去重，保留已暂存的修改。不存在的记录也会缓存，Get 仍返回 ErrSessionNotFound。Redis 同槽、脚本缓存命中且无重试时，一次 Pipeline 预读加一次 Lua 提交，共 2 次往返。需要从第一条记录获取第二个 ID 时仍需分步读取。存储适配器统一实现 `BatchRead(ctx, records)`。单条记录直接 GET，开启副本读取的 Cluster 会通过主节点事务管道读取。

- 提交时校验操作依赖的最早期限。Get(activeOnly=true) 依赖过期和删除时间，Refresh 和 Expire 依赖修改前的删除时间。到达期限返回 ErrConflict。MemoryStore 使用各 Manager 的时钟，时钟函数应快速返回且不要回调存储。Redis 使用服务端时间，请保持应用与服务端时钟同步。
- Redis Batch 每条旧快照和新记录编码后分别最多 64 KiB，超限返回 ErrRecordTooLarge。读取时在收到 GET 响应后、解码前检查，写入时在提交前检查。普通 Manager 不受此限制。
- 回调只执行一次，在同一 goroutine 内调用 Get、Create、Open、Refresh、Expire、Delete。Get 返回副本，修改后需显式 Open。重复操作同一记录仅提交最后状态和事件。
- 回调返回错误时丢弃变更。提交时核对全部读取快照（含不存在、仅读取的记录）。并发修改返回 ErrConflict。禁止在回调中执行外部副作用或直接调用 Manager 写入。
- 每批最多 16 个不同记录。Redis 使用原始字节 CAS 和一次 Lua 提交，参数预算约 1 MiB。沿用现有编码和索引，无法识别先改动再恢复到完全相同字节的情况。旧 Manager 方法的实现不变。
- Lua 先校验再写入，不提供运行时错误回滚。ErrCommitUnknown 表示执行结果无法确认，应核对实际状态。建议在业务记录中保存调用前生成的请求标识。响应丢失时先用标识核实结果，不要直接重放回调。
- 通过仓库 go.work 联编两个模块。独立发布时先发布主模块，再将 store/redis/go.mod 指向含 Batch 的主模块版本。


在独立 Redis 测试实例上比较一条、两条和五条记录续期的耗时（会写入测试数据）。

```sh
SESSION_BATCH_TEST_SOCKET=/path/to/test.sock go test ./store/redis -run '^$' -bench '^BenchmarkBatchRedis$' -benchmem
```
