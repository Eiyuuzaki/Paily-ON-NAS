# 分发

本文档介绍公开订阅接口、查询参数、鉴权方式与选节点算法。

## 工作流程

终端用户请求订阅时，Paily 主服务按以下顺序处理：

1. 校验订阅 token（见下节「鉴权」）。
2. 根据 `tag` 参数选择对应测活视角的存活节点缓存；未指定时使用全局缓存。
3. 若提供 `filter_unlock`，按 `filter_mode` 指定的语义过滤节点。
4. 按「分区分源配额」选点（每地区 CF 每 Worker 与非 CF 节点各自限流）。
5. 对选中节点重新命名，并交由对应格式生成器输出。

整个过程读取内存缓存，不会为每次请求扫描完整数据库。缓存会在测活结果入库后按需重建。

## 订阅地址

启动后，首次缓存重建成功前，订阅请求返回 HTTP 503 和 `Retry-After: 30`。客户端应保留上一份订阅并稍后重试。快照从未非空时同样先返回 503（文案 `subscription pool is empty; waiting for first nodes`，`Retry-After` 随宽限期剩余时间）：它与「停机期间节点全部过期」的冷启动无法区分，不能拿空订阅覆盖客户端旧订阅。宽限期为首次成功重建后 2 小时且至少两次成功重建；期满仍为空判定为真空池（全新安装），返回 200 空内容，不再永久 503。见过非空快照之后变空的真空池直接返回 200。快照刷新失败时继续使用最近一次完整快照，但最长 24 小时；超过上限返回 503。配置快照刷新持续失败超过 1 小时同样返回 503。`/health` 反映数据库可用性，首次分发是否就绪以订阅接口为准。

订阅响应带 `Cache-Control: private, no-store`。同一 IP 订阅 token 校验失败达到 30 次/分钟后，错误 token 返回 429；正确 token 始终放行并清零计数（同 NAT 邻居的失败不会锁死正常客户端）。面板手设 token 与启动校验同标准：占位式弱值（如 `change-me-...`）会被拒绝。

```text
https://your-domain.example/clash
https://your-domain.example/singbox
https://your-domain.example/base64
```

| 地址 | 输出 | 默认下载文件名 |
| --- | --- | --- |
| `/clash` | Clash YAML | `Paily Connect.yaml` |
| `/singbox` | Sing-box JSON | `Paily Connect.json` |
| `/base64` | Base64 文本 | `Paily Connect.txt` |

## 鉴权

订阅正文包含可直接使用的节点凭据，因此三个地址在 `configs.subscribe_token` 非空时都需要 token（`internal/auth/bearer.go` 的
`SubscribeTokenMiddleware`）；该键为空时默认返回 401（订阅禁用）：`auth.subscribe_require_token` 代码默认 true，compose 亦强制 true；仅显式设为 false 时接口才不设防。

```text
/clash?token=<token>                       # 查询参数，Clash 客户端可直接用完整 URL
Authorization: Bearer <token>              # 或放在请求头
```

token 存在数据库 `configs` 表的 `subscribe_token` 键（可在管理界面轮换，无需重启 core），
启动配置 `auth.subscribe_token` 仅作为首次启动的初始值。compose 部署强制设置该 token，`auth.subscribe_require_token` 代码默认 true（compose 亦强制），空 token 时订阅端点逐请求返回 401（订阅禁用），脱离 compose 直跑同样 fail-closed；仅显式设为 false 时空 token 才不设防，启动时打印 warning 提示订阅已暴露。
基础链接可在管理界面的仪表盘和格式配置页面复制。

## 查询参数

| 参数 | 可选值 | 说明 |
| --- | --- | --- |
| `token` | 订阅 token | 见上节「鉴权」；也可改用 `Authorization: Bearer`。 |
| `preset` | `common`、`all`、`other` | **保留但不再影响选点**。地区策略已由「分区分源配额」取代，该参数只传给命名模板。 |
| `tag` | 已配置的测活后端 tag | 仅使用该测活视角最近一次初筛成功的节点。 |
| `filter_unlock` | 以 `\|` 分隔的服务名 | 例如 `netflix\|disney`。 |
| `filter_mode` | `select`、`mark` | 指定流媒体筛选语义，应与 `filter_unlock` 一起显式传入。 |

示例：

```text
/clash?token=<token>
/singbox?token=<token>&tag=hk
/base64?token=<token>&filter_unlock=netflix|disney&filter_mode=select
/clash?token=<token>&filter_unlock=netflix|youtube&filter_mode=mark
```

## 选点算法：分区分源配额

实现见 `internal/distribution/regionquota.go` 的 `SelectRegionQuota`。每次请求都按当前存活池实时计算：

| 步骤 | 规则 |
| --- | --- |
| 1. 丢弃 | 无地区或地区为 `UN` 的节点排除（保证每条都有国旗）；明文 HTTP/SOCKS 默认排除（`dist_allow_plaintext`）。 |
| 2. 分桶 | 每个地区内分成三桶：CF 节点、安全非 CF、自签非 CF。 |
| 3. CF 配额 | 同一 CF Worker 最多 `cf_per_worker_max`（默认 4）个入口——多入口共用一个 Worker 日配额，刷屏只会挤爆 429。 |
| 3b. 质量门槛 | 非 CF 退出须达到 `dist_other_min_score`（默认 0.70）。**数量配额管「最多给几个」，这条管「够不够格」**：不加它，弱区域会用劣质节点把配额填满（2026-11-26 实测 SG 16/16 低于 0.85、DE p90 3.7s）。CF 豁免——CF 共用 Worker，降级时分数同跌，共享门槛会整批踢出。 |
| 3c. 保底 | 一个区域非 CF 全低于门槛时保留其最佳 1 个，但该最佳也须 ≥ `dist_other_fallback_min`（默认 0.35），否则该地区不下发非 CF 节点（CF 配额独立生效）。自签桶同等受限，且区域已有安全幸存者时不许自签补位。 |
| 4. 路径配额 | 其余节点按「同一路径」最多 `dist_per_path_max`（默认 2）个——一台机器的多个端口/UUID 不算冗余。 |
| 5. 非 CF 上限 | 每地区最多 `dist_region_other_max`（默认 16）个非 CF 安全节点。 |
| 6. 自签兜底 | 按 `dist_selfsigned_fallback`：`short`=补满到 `dist_region_other_max`，`empty`=仅地区为空时补，`none`=不补。付费/最高来源的自签由 `dist_allow_paid_selfsigned` 直接算作安全节点。⚠️ 兜底同样受 `dist_other_min_score`/`dist_other_fallback_min` 约束（见 3b/3c）：否则门槛砍掉的配额会被自签节点立刻填回，等于白做。 |
| 7. 排序 | 地区成块输出，地区按「入选节点分数之和」降序；区内按分数降序编号。 |

以上参数均可在管理界面「配置」页实时调整，无需重启。

### Worker 熔断对分发的影响

CF 节点共用同一个 Worker，整体劣化时相对排名不会动，因此由 `worker_health` 表在分发时介入：

| 状态 | 分发行为 |
| --- | --- |
| `open` | 本轮剔除该 Worker（按 SNI 归属）的节点，其他 Worker 与非 CF 不受影响，节点分数不改。 |
| `degraded` / `half_open` | 该 Worker 每地区只保留一个代表以便观察恢复。 |
| `healthy` | 正常按 `cf_per_worker_max` 出点。 |

> 旧的 `?preset=` 地区策略（common/all/other）与全局 `priority_ratio` 名额分配已停用：
> 前者只影响命名模板，后者读入后即丢弃。来源优先级改为在地区内部按
> 「付费/最高 > 公益 > 一手/聚合」排序。

## 流媒体筛选

服务名不区分大小写。

| 模式 | 语义 |
| --- | --- |
| `select` | 节点必须解锁全部指定服务，即交集。 |
| `mark` | 节点至少解锁一个指定服务，即并集；节点名称会显示实际解锁的标记。 |

建议始终显式传入 `filter_mode`。若未传入但带了 `filter_unlock`，服务端默认按 `select`（交集）过滤。

## 输出数量与排序

`dist_max_nodes` 决定单次订阅最多输出的节点数，默认 `200`；`0` 表示不设上限。最多输出 `dist_max_nodes` 个通过过滤（质量门槛等）与配额选出的节点。`dist_*` 配置在面板保存时校验范围（分数 0–1、间隔 1–8760 小时、布尔接受 `0/1/true/false/yes/no/on/off`，空值表示清回默认），非法值会被拒绝而不是静默改义。

输出结果按地区展示顺序排列，同一地区内按评分降序编号。节点名称由命名模板生成，包含解锁标记、等级、国旗、地区、序号和出口标识，详见 [配置与 API](configuration-and-api.md)。

若节点池非空但本次请求选不出任何出口（`tag`/`region`/`filter_unlock` 过窄、质量门槛或熔断），接口返回 HTTP 503 而不是 200 空订阅，客户端保留上一份订阅。只有真空池（见过非空快照后变空，或从未非空但已过空池宽限期）才返回 200 空内容。

`Subscription-Userinfo` 只聚合本次实际下发节点背后的来源额度与最早到期，不再是全池数字。数据通路 verdict（`path_ok`）与流媒体解锁结果的有效期为 7 天：过期证据按「未验证」处理，既不永久拦截也不永久放行。
