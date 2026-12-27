# 评分机制

本文档介绍 Paily 主服务如何根据节点的各种表现计算评分。评分范围为 `0` 到 `1`，数值越高表示节点质量越好，用于在分发时优选节点，并用于节点列表的排序和等级展示。

## 数据来源

评分使用 Paily 测活后端复筛阶段上报的数据，包括详细延迟、抖动和可选下载速度。初筛结果只用于判断存活，不直接参与评分。测活后端如何采集这些数据，见其仓库的 `docs/check-pipeline.md`。

评分按「节点 + 测活后端 tag」分别计算。每个 tag 的评分独立保存，节点最终评分为所有大于 0 的 tag 评分的算术平均。这样可以在不同网络视角下分别衡量节点质量。

⚠️ 只使用 `source = direct` 的记录。借用/推断出来的行（同一入口+SNI 的兄弟节点数据）**不参与**评分、等级与 EWMA——否则会制造出「看起来刚测过」的假新鲜度。

## 失败原因分类

初筛判死时，测活后端会把原因一并上报，存进 `node_initial_checks.fail_reason`。
分值本身仍只看延迟与抖动，但原因能让「这条线到底为什么不行」变得可回答：

| `fail_reason` | 含义 |
| --- | --- |
| `timeout` | 探测超时（丢包、黑洞、线路拥塞） |
| `conn_refused` | 端口拒绝连接 |
| `dns` | 解析失败 |
| `tls_handshake` | TLS 握手失败（常见于协议级拦截） |
| `dial_failed` | 建连失败 |
| `conn_reset` | 连接被重置 |
| `deep_timeout` | 初筛通过但复筛全灭 |
| `semaphore_timeout` | 排队超时，未真正探测 |
| `aborted` | 探测被中断 |
| 空 | 旧版本测活后端写入的历史数据，展示时归为 `unknown` |

聚合视图见 [配置与 API](configuration-and-api.md) 的 `/api/v1/observability/fail-reasons`。

## 时间权重

评分只取该节点、该 tag 最近 **20 条** `direct` 复筛记录，越新的记录权重越高。最新一条记录的序号为 `i = 0`，第 `i` 条记录的权重为 `alpha^i`：

```text
w_i = alpha^i
加权延迟 = Σ(w_i × 延迟_i) / Σw_i
加权抖动 = Σ(w_i × 抖动_i) / Σw_i
```

`alpha` 对应 `score_decay_alpha`，默认 `0.7`。它越接近 `1`，历史记录影响越大；越小，越侧重最近一次复筛。

若某条复筛记录不可达，其延迟/抖动按**各自的归一化锚点**计（`score_max_latency_ms` / `score_max_jitter_ms`），即在该量纲上按最差值处理。

## 延迟分

先把加权延迟按锚点归一，再按 `score_curve` 选定的曲线折算：

```text
latencyX = 加权延迟 / score_max_latency_ms        // 代码默认 1500ms；生产库当前 775ms

exp（生产库当前，score_curve=exp）：延迟分 = exp(-latencyX)

log（代码兜底默认，score_curve=log）：
    x = clamp(latencyX, 0, 1)
    延迟分 = 1 - ln(1 + k × x) / ln(1 + k)         // k = score_latency_curve_k，默认 0.3
```

`score_max_latency_ms` 是「按多差的延迟来归一」的锚点，必须随测活后端的测量方式调整：每个样本都付一次隧道握手时池子躺在 2.0–2.6s，3000ms 才合理；复用连接后同样节点读 300–500ms，再用 3000ms 会把几乎所有节点推到 A 级。

曲线由 `score_curve` 决定：**代码兜底默认是 `log`，生产库配的是 `exp`**。生产选 exp 而不是 log 的理由：指数衰减是渐近的，两倍锚点的节点仍低于 1.5 倍锚点的节点，不会被一起压平到 0。2026-11-20 用 1115 个节点回放，log 曲线把 359 个节点并列在 0，最差十分位的 112 个节点只有 2 个不同取值——而分发最需要区分度的正是这一段。

## 稳定性分

稳定性依据加权抖动计算，锚点同样是 `score_max_jitter_ms`：

```text
jitterX = 加权抖动 / score_max_jitter_ms          // 代码默认 400ms；生产库当前 60ms

exp（生产库当前）：稳定性分 = exp(-jitterX)

log：jitterX 先 clamp 到 [0, 1]
     t = clamp(score_jitter_linear_threshold_ms / score_max_jitter_ms, 0, 1)
     当 jitterX <= t：稳定性分 = 1 - jitterX
     否则：         稳定性分 = (1 - t) × sqrt((1 - jitterX) / (1 - t))
```

`score_jitter_linear_threshold_ms` 默认 `200ms`，仅 log 曲线使用。

## 速度与总分

速度**不参与加权**，而是作为**乘数**作用在质量分上，最终截断在 `1.0`：

```text
质量分 = 延迟分 × wL' + 稳定性分 × wS'
         wL' = score_weight_latency   / (score_weight_latency + score_weight_stability)   // 默认 0.7
         wS' = score_weight_stability / (score_weight_latency + score_weight_stability)   // 默认 0.3

总分 = min(1.0, 质量分 × speedMultiplier(speed_kbps))
```

`speedMultiplier` 在对数尺度上把吞吐映射成倍率，并以中性点归一（中性点恰好映射为 `1.0`，所以「未测速」既不奖励也不惩罚）：

```text
anchor  = score_speed_anchor_kbps        // 默认 32000
neutral = score_speed_neutral_kbps       // 默认 1500
spread  = score_speed_mult_max - score_speed_mult_min    // 默认 1.15 - 0.45 = 0.70

pos(v)  = clamp01( log10(max(v,1)) / log10(anchor) )
lo      = 1 - spread × pos(neutral)
mult    = lo + spread × pos(speed_kbps)
```

`score_speed_mult_min` 与 `score_speed_mult_max` 只以二者差值 `spread` 参与计算，并非倍率的实际下限和上限；计算结果不会被 clamp 到 `[min,max]`。实际区间为 `[lo, lo+spread]`：默认配置下，anchor 处倍率约为 1.21，高于 max 1.15；低速端 `lo` 约为 0.51，高于 min 0.45。门控可另行进一步压低倍率，不可用时倍率为 0。

在曲线之上还有**三条硬规则**：

1. **已测速且** `speed_kbps < score_speed_unusable_kbps`（默认 `400`）→ 倍率直接为 `0`。
2. **已测速且** `speed_kbps < score_speed_gate_kbps`（默认 `8000`）→ 倍率再乘 `score_speed_gate_penalty`（默认 `0.75`）。
3. `speed_kbps = 0` 表示**本次未测速**，按中性点计分，且**不触发规则 1 或规则 2**。

> 规则 2 是 2026-12-07 加的：质量分只由延迟和抖动决定，所以一个 4.4 Mbps/45ms 的节点能在质量上压过一个 512 Mbps/120ms 的节点。实测 872 个 alive 节点，加门控前 S 级（≥0.85）有 169 个、吞吐中位数 10.2 Mbps、最低 0.5 Mbps；加门控后 S 级 101 个、中位数 51.1 Mbps、最低 8.5 Mbps，其余参数与等级阈值都未改。门槛取 8000 是为了让 1 MB/s 的节点仍能过 0.70 分发线（`TestSpeedAnchorSeparatesUsableFromUnusable` 守着这条）。

⚠️ `score_weight_speed` **已不再被读取**——速度从「加权分项」改成了「乘数」，该键只为让旧配置行能解析而保留。改它不会有任何效果，真正的控制项是 `score_speed_mult_min/max`。

### 单位提醒

`speed_kbps` 是单流下载吞吐，单位 **kbps（千比特每秒）**。节点名里的速度标签（如 `47M`）由 `internal/naming.speedLabel` 生成，单位是 **MB/s**（`kbps ÷ 8000`），**不是 Mbps**——`47M` = 47 MB/s ≈ 376 Mbps，`0.8M` = 0.8 MB/s ≈ 6.4 Mbps。

> 2026-12-07 修了前端明细页的同源 bug：原 `speed_kbps / 1024` 会把 512731 kbps（真实 64 MB/s）显示成 500.7 MB/s，高估 7.8 倍。

### 锚点标定历史

`score_speed_anchor_kbps` 曾经写死 `163840`（20.48 MB/s）。2026-12-04 用 14 个节点的端到端实测回放发现：该锚点下 1.6 MB/s 的节点速度项只有 0.28，**好节点也跌破 0.70 分发门槛**，而 37 KB/s 的节点却靠纯延迟分 0.90 照常分发。锚点应该落在池子实际所在的区间，而不是高它一个数量级。

`score_speed_neutral_kbps` 2026-12-06 从 `500`（池中位数）提到 `1500`：拿中位数当中性点时，一半节点在恒等点之上，741 kbps（约 90 KB/s，放不了视频）居然拿到 1.027 的**奖励**倍率；实测 22 个低于 1.5 MB/s 的节点拿 0.70+ 分并挤占订阅位。提到 1500 后它们降到 0.952，而 8 MB/s 保持 1.113。

⚠️ 未测速时 `speed_kbps = 0`，按中性点计分，**只改锚点而不开测速没有效果**，两者必须配套。

最终分数保留 6 位小数。

## 参数与生效时间

上述参数均为动态配置，可在管理界面的「运行时配置」页面修改，默认值和完整清单见 [配置与 API](configuration-and-api.md)。

评分参数写入后会异步刷新已有节点的评分和等级；刷新成功后会触发缓存重建。缓存筛选类参数使用 debounce 重建。刷新失败会记录错误，下一轮 checker 仍可恢复。

每条 `node_tag_scores` 记录同时保存评分参数指纹。节点详情中的 `score_breakdown.stale=true` 表示存储分数使用旧参数，当前分解只供诊断，等待刷新完成后再作最终解释。

## 等级

等级**由评分切分**（`internal/scoring/grade.go` 的 `gradeForScore`），阈值可在「运行时配置」里调整：

| 等级 | 默认最低分 |
| --- | ---: |
| S | ≥ `0.85` |
| A | ≥ `0.78` |
| B | ≥ `0.60` |
| C | ≥ `0.35` |
| D | 低于 `0.35`；评分为 0 时不标注等级 |

阈值对应 `grade_s_min` / `grade_a_min` / `grade_b_min` / `grade_c_min`。

> **注意**：早先按毫秒分档的两条理由都已不成立（评分饱和时无法区分节点；单次抖动尖峰就能把 A 级打到 D 级），所以等级改为从评分切分。等效延迟（`grade_jitter_weight` / `grade_fail_cost_ms` 参与计算）只作展示数字保留。
> 旧键 `grade_s_ms` / `grade_a_ms` / `grade_b_ms` / `grade_c_ms` **从未被任何代码读取**，已于 2026-11-23 从配置表删除，不要再写回。

等级仅用于展示和命名，不影响分发时的选节点权重（分发读 `score`）。