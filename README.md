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

### Linux 上的内存 Store 与 Redis Cluster 并发压测

2026-12-10，在同一台 Ubuntu 20.04.1 x86-64 虚机上运行（Intel Xeon Cascade Lake、8 vCPU、约 16 GiB 内存、Go 1.23.0、`GOMAXPROCS=8`）。内存 Store 与程序同进程。Redis 使用 3 主 3 从的共享 Redis 6.2.14 Cluster，网络访问主节点，默认 JSON 编码，64 个用户桶，每个主节点的 `maxmemory` 为 1 GiB。

32 个工作协程以多会话模式逐档写入 1,000、10,000、100,000 个用户。每用户 5 条会话，Payload 为空，事件关闭，有效期 24 小时，删除期限 48 小时。每档先 `Open`，再从已有数据中抽样 `Get`、`Refresh`、`ListByUser`。每轮完成 500,000 次创建和 41,000 次抽样调用。客户端保存库签发的 ID，核对读取和续期后的 ID、归属及列表内全部 5 条会话。[压测程序](store/redis/cmd/sessionbench)

#### Redis 新建会话 A/B 对照

两种实现使用相同的分桶、编解码和压测程序。在同一台机器、同一集群上交替运行“原版 → 优化版”共三组，每轮使用独立随机前缀，完成清理后再开始下一轮。原版用 `WATCH` 事务创建，优化版用同槽 Lua 脚本创建。两者均计入签发随机 ID 的耗时。各指标独立取三轮中位数，吞吐量使用成功调用数除以该阶段并发执行的墙钟时间，容量检查、阶段间 GC 与清理耗时另计。

| 累计用户 / 会话 | 创建吞吐（原版 → 优化版，次/秒） | 吞吐倍数 | 创建 P99（原版 → 优化版，ms） | 三主节点 CPU 毫秒 / 千次创建（原版 → 优化版） |
| ---: | ---: | ---: | ---: | ---: |
| 1,000 / 5,000 | 1,940 → 6,915 | 3.57× | 41.29 → 23.94 | 196.8 → 120.1 |
| 10,000 / 50,000 | 2,138 → 7,239 | 3.39× | 40.45 → 21.42 | 168.1 → 98.6 |
| 100,000 / 500,000 | 2,292 → 7,326 | 3.20× | 40.10 → 20.25 | 164.0 → 94.1 |

最大档每轮新增 450,000 条会话。原版三轮创建吞吐为 1,987、2,292、2,901 次/秒，优化版为 7,182、7,326、7,868 次/秒，P99 中位数下降 49.5%。CPU 来自创建阶段前后对三个主节点 `INFO CPU` 的采样，按新增会话数折算，包含共享集群同期其他流量。固定 32 并发的结果用于比较两种实现。

#### 当前版本吞吐量（次/秒）

内存 Store 和优化版 Redis 各取三轮中位数。三档分别新增 5,000、45,000、450,000 条会话。`Get` 和 `Refresh` 每档各 5,000 次，`ListByUser` 每档分别取样 1,000、5,000、5,000 个用户。

| 累计用户 / 会话 | 后端 | Open | Get | Refresh | ListByUser |
| ---: | --- | ---: | ---: | ---: | ---: |
| 1,000 / 5,000 | 内存 | 220,496 | 1,885,766 | 324,914 | 665,433 |
| 1,000 / 5,000 | Redis Cluster | 6,915 | 10,337 | 1,869 | 3,217 |
| 10,000 / 50,000 | 内存 | 175,560 | 1,011,058 | 271,766 | 564,659 |
| 10,000 / 50,000 | Redis Cluster | 7,239 | 7,058 | 1,881 | 3,639 |
| 100,000 / 500,000 | 内存 | 168,532 | 1,447,815 | 236,471 | 806,346 |
| 100,000 / 500,000 | Redis Cluster | 7,326 | 8,403 | 2,071 | 3,924 |

#### 最大档单次调用延迟

| 操作 | 内存 P50 / P95 / P99（µs） | Redis Cluster P50 / P95 / P99（ms） |
| --- | ---: | ---: |
| Open | 3.32 / 87.41 / 2,554.96 | 2.37 / 12.24 / 20.25 |
| Get | 1.78 / 2.80 / 11.45 | 2.10 / 11.17 / 17.37 |
| Refresh | 3.41 / 11.15 / 1,772.06 | 12.94 / 31.89 / 42.18 |
| ListByUser | 4.84 / 10.94 / 19.92 | 5.75 / 18.05 / 22.70 |

内存 `Get` 的 5,000 次调用每轮只持续 1.92–8.19 ms，容易受进程调度影响。

#### 各档结束时的内存占用（MiB）

| 会话数 | 内存 Store 进程 Go 堆 / RSS | Redis 客户端进程 Go 堆 / RSS | Redis 三个主节点合计较起点增量 | 占用最高的主节点 |
| ---: | ---: | ---: | ---: | ---: |
| 5,000 | 2.6 / 15.3 | 1.8 / 17.8 | 6.5 | 97.7 |
| 50,000 | 19.1 / 39.4 | 5.4 / 24.9 | 36.2 | 108.4 |
| 500,000 | 192.3 / 260.2 | 39.9 / 98.6 | 329.6 | 213.7 |

进程数据来自每档结束后主动 GC 的快照，包括压测程序持有的 ID 列表。最大档 ID 文本在内存后端和 Redis 客户端分别占 20.5 MiB、23.4 MiB。Redis 用量取自三个主节点，副本另计。

全部 9 轮压测均为零错误。Redis 的 6 轮对照中，主节点驱逐计数均保持不变，每轮清理 600,064 个测试键并复查剩余 0 个。独立命名空间验证了 12 个请求并发创建同一 ID 时只有 1 个成功，撤销后、清理索引前重放创建被拒绝。单会话模式下 8 个并发登录仅留下 1 条活跃会话，跨桶换绑被拒绝，撤销和清理后键数为 0。

#### 复现 Linux 压测

从仓库根目录通过 `go.work` 联编两个 Go 模块。在优化前、后两份源码中分别执行下列命令，使用同一版本的压测程序，将二进制分别命名为 `before`、`after` 并复制到同一台 Linux 压测机。

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o sessionbench ./store/redis/cmd/sessionbench
```

在压测机上设置逗号分隔的 `REDIS_ADDRS`，使用 Bash 执行。压测程序会检查测试前缀为空、监控各主节点容量和驱逐计数，结束时清理本轮数据。

```bash
export GOMAXPROCS=8
args=(-workers 32 -samples 5000 -users 1000,10000,100000)
read -rsp 'Redis password: ' bench_password && echo
for trial in 1 2 3; do
    for version in before after; do
        prefix="sessionbench-$(openssl rand -hex 8)"
        printf '%s\n' "$bench_password" | "./$version" -backend redis "${args[@]}" \
            -addrs "${REDIS_ADDRS:?set REDIS_ADDRS first}" -prefix "$prefix" || exit 1
    done
done
unset bench_password
for trial in 1 2 3; do ./after -backend memory "${args[@]}" || exit 1; done
```

## 测试

```bash
go test . -count=1
go test ./store/memory -count=1
go test ./store/redis/... -count=1
go test . -bench . -benchmem -run '^$'
go test ./store/redis/... -bench . -benchmem -run '^$'
```

CI（[`.github/workflows/ci.yml`](.github/workflows/ci.yml)）在 **Go 1.19 / 1.21 / 1.23 / stable** 上分别跑单元测试与 benchmark（`fail-fast: false`，任一版本失败不影响其余矩阵）。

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
