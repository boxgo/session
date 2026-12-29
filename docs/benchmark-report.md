# Benchmark report

- Commit: `e9396b81c354f074a3d4175d4e46376028205992`
- Go: `go1.27.5`
- GOOS/GOARCH: `linux/amd64`
- Count / benchtime: `5` / `300ms`
- Redis: `redis-server unix socket + per-benchmark redis-server; sessionbench 使用本机 3 主 Redis Cluster`

数字取各样本的中位数。GitHub 托管 runner 有噪声，PR 对照以 `benchstat` 为准。

## 当前结果

| Benchmark | ns/op | 次/秒 | B/op | allocs/op | 样本 |
| --- | ---: | ---: | ---: | ---: | ---: |
| `BenchmarkBatchRedis/1/preload-4` | 53.45 µs | 18,708 | 4,254 | 65.0 | 5 |
| `BenchmarkBatchRedis/1/serial-4` | 51.45 µs | 19,434 | 4,247 | 65.0 | 5 |
| `BenchmarkBatchRedis/2/preload-4` | 68.75 µs | 14,546 | 8,383 | 122.0 | 5 |
| `BenchmarkBatchRedis/2/serial-4` | 92.63 µs | 10,796 | 8,286 | 119.0 | 5 |
| `BenchmarkBatchRedis/5/preload-4` | 122.36 µs | 8,172 | 22,645 | 279.0 | 5 |
| `BenchmarkBatchRedis/5/serial-4` | 233.98 µs | 4,274 | 22,423 | 282.0 | 5 |
| `BenchmarkCodecMarshal/json-4` | 1.29 µs | 772,201 | 496 | 11.0 | 5 |
| `BenchmarkCodecMarshal/msgpack-4` | 638.4 ns | 1,566,416 | 400 | 6.0 | 5 |
| `BenchmarkCodecMarshal/sonic-4` | 421.0 ns | 2,375,297 | 413 | 5.0 | 5 |
| `BenchmarkCodecUnmarshal/json-4` | 1.85 µs | 539,665 | 664 | 11.0 | 5 |
| `BenchmarkCodecUnmarshal/msgpack-4` | 954.5 ns | 1,047,669 | 672 | 17.0 | 5 |
| `BenchmarkCodecUnmarshal/sonic-4` | 708.1 ns | 1,412,230 | 842 | 9.0 | 5 |
| `BenchmarkManagerGetMemoryScale/sessions_10-4` | 53.4 ns | 18,733,608 | 144 | 1.0 | 5 |
| `BenchmarkManagerGetMemoryScale/sessions_100-4` | 55.6 ns | 17,998,560 | 144 | 1.0 | 5 |
| `BenchmarkManagerGetMemoryScale/sessions_1000-4` | 60.5 ns | 16,518,005 | 144 | 1.0 | 5 |
| `BenchmarkManagerGetMemoryScale/sessions_5000-4` | 93.9 ns | 10,654,166 | 144 | 1.0 | 5 |
| `BenchmarkManagerGetRedisScale/sessions_10-4` | 26.44 µs | 37,816 | 689 | 17.0 | 5 |
| `BenchmarkManagerGetRedisScale/sessions_100-4` | 26.47 µs | 37,774 | 692 | 17.0 | 5 |
| `BenchmarkManagerGetRedisScale/sessions_1000-4` | 26.52 µs | 37,703 | 692 | 17.0 | 5 |
| `BenchmarkManagerGetRedisScale/sessions_5000-4` | 26.67 µs | 37,493 | 699 | 17.0 | 5 |
| `BenchmarkManagerListActiveUsersRedis-4` | 404.20 µs | 2,474 | 92,257 | 1,553.0 | 5 |
| `BenchmarkManagerListByUserMemory-4` | 57.58 µs | 17,368 | 156,928 | 1,025.0 | 5 |
| `BenchmarkManagerListByUserMemoryEventOff-4` | 57.26 µs | 17,463 | 156,928 | 1,025.0 | 5 |
| `BenchmarkManagerListByUserMemoryScale/sessions_10-4` | 547.9 ns | 1,825,151 | 1,520 | 11.0 | 5 |
| `BenchmarkManagerListByUserMemoryScale/sessions_100-4` | 4.83 µs | 206,825 | 15,296 | 101.0 | 5 |
| `BenchmarkManagerListByUserMemoryScale/sessions_1000-4` | 55.50 µs | 18,017 | 152,192 | 1,001.0 | 5 |
| `BenchmarkManagerListByUserMemoryScale/sessions_5000-4` | 552.02 µs | 1,812 | 760,960 | 5,001.0 | 5 |
| `BenchmarkManagerListByUserRedis-4` | 2.29 ms | 437 | 774,342 | 15,479.0 | 5 |
| `BenchmarkManagerListByUserRedisEventOff-4` | 2.28 ms | 438 | 774,473 | 15,481.0 | 5 |
| `BenchmarkManagerListByUserRedisScale/sessions_10-4` | 54.65 µs | 18,299 | 8,061 | 174.0 | 5 |
| `BenchmarkManagerListByUserRedisScale/sessions_100-4` | 265.07 µs | 3,773 | 77,116 | 1,511.0 | 5 |
| `BenchmarkManagerListByUserRedisScale/sessions_1000-4` | 2.24 ms | 446 | 755,308 | 15,121.0 | 5 |
| `BenchmarkManagerListByUserRedisScale/sessions_5000-4` | 11.41 ms | 88 | 3,766,931 | 75,649.0 | 5 |
| `BenchmarkManagerOpenMemoryMulti-4` | 1.25 µs | 798,085 | 907 | 10.0 | 5 |
| `BenchmarkManagerOpenMemoryMultiEventOff-4` | 1.25 µs | 798,085 | 910 | 10.0 | 5 |
| `BenchmarkManagerOpenMemoryScale/sessions_10-4` | 970.6 ns | 1,030,291 | 588 | 5.0 | 5 |
| `BenchmarkManagerOpenMemoryScale/sessions_100-4` | 957.9 ns | 1,043,950 | 580 | 5.0 | 5 |
| `BenchmarkManagerOpenMemoryScale/sessions_1000-4` | 1.00 µs | 995,025 | 604 | 5.0 | 5 |
| `BenchmarkManagerOpenMemoryScale/sessions_5000-4` | 1.01 µs | 986,193 | 626 | 5.0 | 5 |
| `BenchmarkManagerOpenRedisCodecEventOff/json-4` | 88.62 µs | 11,283 | 4,321 | 104.0 | 5 |
| `BenchmarkManagerOpenRedisCodecEventOff/msgpack-4` | 85.74 µs | 11,663 | 4,416 | 99.0 | 5 |
| `BenchmarkManagerOpenRedisCodecEventOff/sonic-4` | 81.94 µs | 12,205 | 4,545 | 98.0 | 5 |
| `BenchmarkManagerOpenRedisMulti-4` | 82.82 µs | 12,074 | 3,777 | 94.0 | 5 |
| `BenchmarkManagerOpenRedisMultiEventOff-4` | 85.01 µs | 11,764 | 3,777 | 94.0 | 5 |
| `BenchmarkManagerOpenRedisScale/sessions_10-4` | 85.77 µs | 11,659 | 3,800 | 93.0 | 5 |
| `BenchmarkManagerOpenRedisScale/sessions_100-4` | 82.89 µs | 12,064 | 3,799 | 93.0 | 5 |
| `BenchmarkManagerOpenRedisScale/sessions_1000-4` | 83.68 µs | 11,950 | 3,800 | 93.0 | 5 |
| `BenchmarkManagerOpenRedisScale/sessions_5000-4` | 77.35 µs | 12,928 | 3,799 | 93.0 | 5 |
| `BenchmarkManagerRefreshMemory-4` | 192.1 ns | 5,205,622 | 288 | 2.0 | 5 |
| `BenchmarkManagerRefreshMemoryEventOff-4` | 171.4 ns | 5,834,306 | 288 | 2.0 | 5 |
| `BenchmarkManagerRefreshRedis-4` | 78.25 µs | 12,779 | 3,424 | 84.0 | 5 |
| `BenchmarkManagerRefreshRedisCodecEventOff/json-4` | 74.26 µs | 13,467 | 4,076 | 97.0 | 5 |
| `BenchmarkManagerRefreshRedisCodecEventOff/msgpack-4` | 76.94 µs | 12,997 | 4,129 | 98.0 | 5 |
| `BenchmarkManagerRefreshRedisCodecEventOff/sonic-4` | 79.35 µs | 12,602 | 5,130 | 89.0 | 5 |
| `BenchmarkManagerRefreshRedisEventOff-4` | 75.23 µs | 13,292 | 3,421 | 84.0 | 5 |

## sessionbench（Redis Cluster）

负载与 README 压测程序相同：每用户 5 条会话，按 1,000 / 10,000 / 100,000 用户递增。
CI 在 runner 本机拉起 3 主 Redis Cluster，数字用于观察同一流水线前后变化。

- 后端: `redis`
- Codec: `json`
- Workers / samples: `32` / `5000`
- 轮次: `1`
- 错误数: `0`

- 清理后剩余键: `0`

### 吞吐（次/秒）

| 累计用户 / 会话 | Open | Get | Refresh | ListByUser |
| ---: | ---: | ---: | ---: | ---: |
| 1,000 / 5,000 | 76,101 | 151,097 | 34,944 | 48,959 |
| 10,000 / 50,000 | 91,888 | 144,760 | 38,923 | 53,279 |
| 100,000 / 500,000 | 91,233 | 172,288 | 36,372 | 53,215 |

最大档 100,000 用户延迟（P50 / P95 / P99，ms）：

| 操作 | P50 | P95 | P99 |
| --- | ---: | ---: | ---: |
| Open | 0.29 | 0.75 | 1.13 |
| Get | 0.16 | 0.38 | 0.49 |
| Refresh | 0.80 | 1.57 | 2.40 |
| ListByUser | 0.51 | 1.21 | 1.77 |

## Batch 对照（Redis Cluster）

同一用户下，连续两次 `Manager` 调用对照 Batch 一次提交。
创建阶段分别写入两个前缀下的凭证会话和账号会话；读取阶段对已有记录做一次 Get 加一次 Refresh。
CI 在 runner 本机 3 主 Redis Cluster 上运行，数字用于观察同一流水线前后变化。

- Workers / calls: `32` / `8000`
- 轮次: `1`
- 错误数: `0`

- 清理后剩余键: `0`

### 连续调用与 Batch

| 调用 | 吞吐（次/秒） | 相对连续调用 | P50（ms） | P95（ms） | P99（ms） |
| --- | ---: | ---: | ---: | ---: | ---: |
| 连续 Create + Create | 42,283 | 1.00x | 0.65 | 1.55 | 2.19 |
| Batch 内两次 Create | 48,921 | 1.16x | 0.53 | 1.54 | 2.32 |
| 连续 Get + Refresh | 31,189 | 1.00x | 0.92 | 1.95 | 2.49 |
| Batch 内 Get + Refresh | 34,720 | 1.11x | 0.82 | 1.81 | 2.49 |
| Batch 内 Preload 后 Get + Refresh | 39,187 | 1.26x | 0.70 | 1.70 | 2.40 |
