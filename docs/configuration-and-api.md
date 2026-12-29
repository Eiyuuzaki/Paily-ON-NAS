# 配置与 API

本文档介绍 Paily 主服务的配置层次、可调参数、筛选引擎、节点命名与出口标识，以及接口权限划分。

## 配置层次

Paily 主服务的配置分为两层：

1. **启动配置**：通过 YAML 文件或环境变量提供，涵盖监听端口、数据库、认证和测活后端列表等，需重启生效。
2. **动态配置**：保存在数据库中，涵盖评分、分发、历史保留和命名等参数，可在管理界面修改，无需重启。

启动配置的优先级为：

```text
环境变量 > YAML 配置文件 > 内置默认值
```

环境变量统一以 `PAILY_` 为前缀，嵌套键中的 `.` 替换为 `_`。例如 `server.port` 对应 `PAILY_SERVER_PORT`。

## 启动配置

| YAML 键 | 环境变量 | 说明 |
| --- | --- | --- |
| `server.port` | `PAILY_SERVER_PORT` | HTTP 监听端口（1–65535），内置默认值 `21380`。 |
| `server.lan_port` | `PAILY_SERVER_LAN_PORT` | 直连订阅使用的宿主侧端口。默认 0 表示跟随 `server.port`。Compose 会注入 `CORE_PORT`，必须是 1–65535 的纯数字端口。 |
| `server.lan_bind` | `PAILY_SERVER_LAN_BIND` | 宿主侧绑定地址，Compose 从 `.env` 的 `CORE_BIND` 传入（方括号已剥离）。填具体 LAN IP 时直连订阅链接直接携带该 IP，不依赖打开面板用的主机名/网卡；不设或全网卡（`0.0.0.0`/`::`）时链接用面板主机名。 |
| `server.lan_via_ui` | `PAILY_SERVER_LAN_VIA_UI` | 为 true 时，局域网订阅使用 UI 同源反代。默认根据 `server.lan_bind` 判断：回环 IP 或 `localhost` 走反代，其余（具体 LAN IP、全网卡、未设）直连。显式设置可覆盖自动判定。前端配置的 `VITE_API_BASE` 优先。 |
| `server.cors_origins` | `PAILY_SERVER_CORS_ORIGINS` | 精确允许的浏览器 Origin；`*` 会被忽略。 |
| `server.trusted_proxies` | `PAILY_SERVER_TRUSTED_PROXIES` | 可信反向代理 IP/CIDR 列表；二进制默认空 = 不信任任何代理，ClientIP 取连接地址，登录节流不会被伪造 `X-Forwarded-For` 绕过；非法 IP/CIDR 启动失败。Compose 部署使用 docker-compose.yml 中 ui（nginx）服务的固定地址，须与该文件中配置的可信代理地址一致，经 UI 的登录按真实客户端 IP 节流；不要放宽成整个网段。 |
| `server.verbose` | `PAILY_SERVER_VERBOSE` | 是否记录全部请求。 |
| `database.type` | `PAILY_DATABASE_TYPE` | `postgres`（默认）或 `sqlite`；sqlite 驱动为纯 Go 实现，`CGO_ENABLED=0` 的发布二进制也可用，生产仍推荐 `postgres`。 |
| `database.dsn` | `PAILY_DATABASE_DSN` | 数据库 DSN；内置默认为空，必须通过配置文件或环境变量显式提供，为空时启动失败。 |
| `database.max_open_conns` | `PAILY_DATABASE_MAX_OPEN_CONNS` | 连接池最大打开连接数；0 = 内置默认（6）。 |
| `database.max_idle_conns` | `PAILY_DATABASE_MAX_IDLE_CONNS` | 连接池最大空闲连接数；0 = 内置默认（2）。 |
| `database.conn_max_lifetime_minutes` | `PAILY_DATABASE_CONN_MAX_LIFETIME_MINUTES` | 连接最长存活分钟数；0 = 内置默认（30）。 |
| `auth.admin_password` | `PAILY_AUTH_ADMIN_PASSWORD` | 管理员密码或 bcrypt 哈希；必填且不可为占位值。明文至少 8 字符；bcrypt 哈希 cost 至少 10。 |
| `auth.service_secret` | `PAILY_AUTH_SERVICE_SECRET` | Paily Fetch、Paily 测活后端和源提交器使用的服务密钥；必填，至少 16 字符，不可为占位值。 |
| `auth.jwt_secret` | `PAILY_AUTH_JWT_SECRET` | JWT HMAC 密钥；必填，至少 32 字符，不可为占位值。 |
| `auth.subscribe_token` | `PAILY_AUTH_SUBSCRIBE_TOKEN` | `/clash` `/singbox` `/base64` 的订阅 token 初始值；运行期以 `configs.subscribe_token` 为准（可热改）。compose 部署必填（未设拒绝启动）；`auth.subscribe_require_token` 代码默认即为 true，空 token 时订阅返回 401，不无鉴权放行（脱离 compose 直跑同样如此），开放必须显式写 false。 |
| `auth.subscribe_require_token` | `PAILY_AUTH_SUBSCRIBE_REQUIRE_TOKEN` | 默认 true：`subscribe_token` 为空时订阅返回 401（fail-closed）。仅在明确接受无鉴权分发时才显式设 false，启动时仍会警告。Compose 固定注入 true。 |
| `checkers` | `PAILY_CHECKERS` | 测活后端的 JSON 数组。每项填写 `tag`、`secret` 和 `default_preset`。设置后会整体覆盖配置文件中的列表。Compose 部署请直接在 core 和 check 的 YAML 中配置相同的测活密钥。 |
| `checkers[].tag` | 配置文件 | 测活后端 tag；必填非空。 |
| `checkers[].secret` | 配置文件 | 该测活后端专用密钥；必填，至少 16 字符，不可为占位值。 |
| `checkers[].default_preset` | 配置文件 | 该 tag 订阅未指定 preset 时的默认预设。 |
| `default_preset` | `PAILY_DEFAULT_PRESET` | 全局默认预设。 |

> 启动校验是 fail-closed 的：`server.port` 越界、`server.trusted_proxies` 含非法 IP/CIDR、`database.dsn` 为空、`checkers[].tag` 为空、密钥为占位值或过短（`jwt_secret` < 32、`service_secret` / `checkers[].secret` / 非空 `subscribe_token` < 16、明文 admin < 8 或 bcrypt cost < 10），以及任一认证值带首尾空白，都会拒绝启动。

## 动态配置

动态配置可在管理界面的「运行时配置」页面修改，首次启动时会写入缺失的键。

> 以下清单与代码里的 `internal/db/model/config.go` → `DefaultConfigs` 一一对应，
> 新增配置键时请同步本表。

| 分类 | 键 | 默认值 | 说明 |
| --- | --- | ---: | --- |
| 分发 | `dist_max_nodes` | `200` | 单次订阅最多输出的节点数。 |
| 分发 | `node_distribute_filter` | 空 | 命中表达式的节点不进入分发缓存。 |
| 分发 | `cf_per_worker_max` | `4` | 每地区、每个 CF Worker 最多出的入口数。 |
| 分发 | `dist_region_other_max` | `16` | 每地区非 CF 安全节点上限。 |
| 分发 | `dist_per_path_max` | `2` | 同一路径最多出的节点数，防一台机器用多端口刷满配额。 |
| 分发 | `dist_allow_paid_selfsigned` | `1` | 允许付费/最高来源使用自签证书。 |
| 分发 | `dist_selfsigned_fallback` | `short` | 自签兜底：`short` 补满 / `empty` 仅空地区 / `none` 不用。 |
| 分发 | `dist_allow_plaintext` | `0` | 允许明文 HTTP/SOCKS 进订阅（危险，默认关）。 |
| 分发 | `dist_require_ipv4` | `0` | 只出有 A 记录的端点（面向纯 v4 客户端）。 |
| 分发 | `distribute_per_egress_max` | `16` | 同一出口最多分发几个节点。**仍然生效**：`selector.go` 的 `capByEgress()` 在 `SelectWithPreset` 里按出口聚合后截断。此前本文与界面都标它已废弃，是错的（2026-12-05 核实代码调用链后更正）。与 `dist_per_path_max` 是两个维度：前者按出口，后者按 (服务器,路径)。 |
| 分发 | `priority_ratio` | — | 旧参数，已停止读取，界面隐藏。 |
| 分发 | `ech_enabled` | `1` | 允许按节点实测证据添加 ECH。`0` 只停用自动添加，保留源节点自带配置。 |
| 分发 | `ech_checker_tag` | `local` | 未指定订阅 `tag` 时，采用此测点的 ECH 对照证据；指定 `tag` 时使用对应测点。仅使用同节点、同配置、近 3 小时的最新实测结果。 |
| 存活 | `node_alive_check_window_minutes` | `240` | 以最新观测为终点，至多取最近 3 票，单位分钟；`0` 仅用本轮。 |
| 存活 | `node_alive_sparse_hours` | `24` | 主窗口内仅 1 票时补前一次观测的最大跨度；`0` 禁止补票。见[节点池](node-pool.md)。 |
| 存活 | `check_dead_proof_rounds` | `4` | 观察期内初筛记录不足该数的死节点每轮复测，不是判死票数。 |
| 存活 | `check_dead_probation_hours` | `24` | 新节点的全测窗口：入库超过该小时数后，死节点按轮转档位探测，不再每轮全测。`0` 表示所有死节点都只按轮转。 |
| 存活 | `check_rep_per_server` | `2` | 同一入口每轮探测的代表数，最少为 1。 |
| 存活 | `check_rep_min_group` | `3` | 活节点数不超过该值的小组不抽代表，全部实探。 |
| 评分 | `score_decay_alpha` | `0.7` | 评分的时间衰减系数。 |
| 评分 | `score_weight_latency` | `0.7` | 延迟权重。 |
| 评分 | `score_weight_stability` | `0.3` | 稳定性权重。 |
| 评分 | `score_weight_speed` | — | 旧兼容键，速度已改为倍率，不再生效。 |
| 评分 | `score_speed_anchor_kbps` | `32000` | 速度倍率上锚点，单位 kbps；不等同于速度门控阈值。 |
| 测活 | `check_speed_refresh_hours` | `168` | 测速结果保鲜期，0 仅关闭保鲜期限制。 |
| 测活 | `check_speed_group_top` | `2` | 每组参与测速的高分候选数，0 关闭分组限制。 |
| 评分 | `score_latency_curve_k` | `0.3` | 延迟曲线参数。 |
| 评分 | `score_jitter_linear_threshold_ms` | `200` | 抖动分段阈值，单位毫秒。 |
| 评分 | `score_max_latency_ms` | `1500` | 延迟归一化锚点；改测量路径后必须同步。 |
| 评分 | `score_max_jitter_ms` | `400` | 抖动归一化锚点。 |
| 评分 | `score_history_since` | — | 评分只取该 RFC3339 时间之后的复筛记录。 |
| 评分 | `grade_jitter_weight` | `2.0` | 抖动向等效延迟的折算权重。 |
| 评分 | `grade_fail_cost_ms` | `3000` | 失败占比的等效延迟惩罚（毫秒）。 |
| 评分 | `grade_s_min` / `_a_min` / `_b_min` / `_c_min` | `0.85` / `0.78` / `0.60` / `0.35` | **等级阈值，按评分划级**（`scoring.go` → `gradeForScore`）。 |
| 命名 | `node_name_template` | 见代码 | 节点命名表达式模板。 |
| 命名 | `default_sponsor_text` | 空 | 没有出口标识规则命中时追加的文案。 |
| 历史 | `fetch_dead_window_days` | `7` | 抓取失效判定天数；`0` 关闭该判定。 |
| 历史 | `node_dead_window_days` | `4` | 节点测活失效判定天数；`0` 关闭该判定。 |
| 历史 | `fetch_history_window_days` | `7` | 抓取历史基础保留天数；`0` 停止定期清理。 |
| 历史 | `check_run_history_days` | `7` | 测活历史基础保留天数；`0` 停止定期清理。 |
| 历史 | `cleanup_interval_minutes` | `30` | 清理间隔，单位分钟。 |
| 分发 | `dist_profile_update_interval` | `24` | 建议客户端更新订阅的间隔，单位小时。无流量额度时也会返回此响应头。 |
| 池子 | `ingress_max_per_endpoint` | `3` | 同一 `server:port` 最多准入的新节点数。 |
| 池子 | `ingress_zero_yield_quota` | `20` | 零产出协议（ss/ssr/hysteria2/socks5/tuic/anytls/wireguard）各自的池内上限。 |
| 分发 | `dist_cf_port_variants` | `8443` | 自建 Worker 额外渲染的 TLS 端口（逗号分隔，空=关闭）。端口是平台属性，零探测成本。 |
| 池子 | `ingress_max_new_per_source` | `40` | 优先级 0 来源每轮可引入的新节点数（更高优先级来源不限）。 |
| 池子 | `ingress_backlog_soft` | `50` | 积压限流起点：该源“已入库但未测”的节点数超过此值即开始限流。`0` 关闭限流。 |
| 池子 | `ingress_backlog_hard` | `200` | 重度积压阈值，超过后走更紧的配额。 |
| 池子 | `ingress_backlog_soft_cap` | `30` | 积压超起点后，该源每轮最多新增的节点数。 |
| 池子 | `ingress_backlog_hard_cap` | `10` | 积压超重度阈值后，该源每轮最多新增的节点数。 |
| 池子 | `node_never_alive_retention_days` | `1` | 从未存活节点的归档保留天数，`0` 关闭。 |
| 池子 | `node_never_alive_min_checks` | `5` | 从未存活节点再按次数归档：已测满该次数即归档，不看年龄。`0` 关闭。 |
| 池子 | `node_dead_retention_days` | `3` | 曾活后死节点（最后一次成功早于该天数）的保留天数，`0` 关闭。 |
| 文件名 | `filename_clash` | `Paily Connect.yaml` | Clash 下载文件名。 |
| 文件名 | `filename_singbox` | `Paily Connect.json` | Sing-box 下载文件名。 |
| 文件名 | `filename_base64` | `Paily Connect.txt` | Base64 下载文件名。 |

`dead_latency_ms` 会写入默认配置，但当前不参与存活判定；不可达以初筛的延迟 `-1` 表示。

## 筛选引擎

筛选引擎基于 [expr-lang](https://expr-lang.org/)，用于管理端的节点与来源搜索、表达式预览、分发缓存过滤和出口标识匹配。布尔表达式应返回 `true` 或 `false`。

```text
# 排除未知地区或低评分节点
Region == "UN" || Score < 0.35

# 匹配 VLESS 且评分较高的节点
Protocol == "vless" && Score >= 0.7
```

节点表达式中可读取以下字段：

```text
Server, Protocol, Password, Hash, Region, Alive, Score,
SourceIDs, Sources, RawConfig, Streaming
```

来源表达式中可读取以下字段：

```text
ID, Identifier, Info, Status, Type, Origin, Content, Priority
```

## 节点命名与出口标识

`node_name_template` 是返回字符串的表达式模板，默认输出形如：

```text
[解锁服务] 等级 - 国旗 地区 序号 出口标识
```

序号按地区内评分排序后单独编号，例如 `hk01`、`hk02`、`tw01`。解锁标记仅在指定了流媒体筛选且满足显示条件时出现。

出口标识规则依据 `priority` 从小到大依次匹配，后匹配项覆盖前项，因此数值更大的 priority 最终获胜。没有任何匹配时使用 `default_sponsor_text`。

## 格式配置

管理界面的「格式配置」页面可管理 `clash`、`singbox`、`base64` 各自的 JSON 配置。Paily 主服务将这些内容视为由格式生成器定义的不透明 JSON，修改前建议读取并备份当前配置。格式生成能力来自 Paily Fetch 的格式模块；Clash 与 Sing-box 的模板编写方法见 [订阅模板](templates.md)。

## 筛选表达式

基于 [expr-lang](https://expr-lang.org/)，用于节点/来源搜索、过滤预览、分发缓存过滤和命名模板。
布尔表达式应返回 `true` 或 `false`。

**节点可用字段**：

```text
Server, Protocol, Password, Hash, Region, Alive, Score, Latency,
SourcePriority, SourceIDs, Sources, RawConfig, Streaming
```

> `Latency` 是本仓库新增的字段（毫秒，-1 表示不可达）。
> `SourcePriority` 也是新增的（0 公益 / 1 机场 / 2 最高），可直接用于区分优先级来源。

常用写法：

| 目的 | 表达式 |
| --- | --- |
| 排除中国大陆和未知地区 | `Region == "CN" \|\| Region == "UN"` |
| 排除高延迟 | `Latency > 800` |
| 排除低分节点 | `Score < 0.3` |
| 只看这几个地区 | `!(["HK","TW","SG","JP","US"] contains Region)` |
| 排除非机场节点（分发过滤，只保留机场） | `SourcePriority < 1` |
| 组合 | `Region == "CN" \|\| Region == "UN" \|\| Latency > 800` |

来源搜索和预览支持 `ID, Identifier, Info, Status, Type, Origin, Content, Priority`。例如 `Origin == "free-list" && Priority == 0` 会选出优先级为 0 的公益列表来源。

> 注意：`node_distribute_filter` 的语义是「**返回 `true` 的节点被排除**」，
> 所以上表写的是"排除"而不是"保留"。

> 预览/搜索与分发共用同一表达式环境构造（地区归一化、AI gate、IPv6 raw
> server 重写、Streaming 只读 direct 深检行），但预览没有 checker tag
> 作用域：`Score` 是全局分、`Streaming`/`Latency` 是跨 tag 最新值，且预览
> 包含 dead/过期节点（可用 `Alive` 字段过滤），分发缓存只含 alive 且新鲜
> 的节点并按 tag 求值。多 tag 池里预览是近似，单 tag 时与分发一致。

预览表达式（不改动配置）：

```bash
curl -X POST http://127.0.0.1:21380/api/v1/filter/preview \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"expr":"Latency > 800","target":"node"}'
```

修改分发过滤器：

```bash
# 注意 body 是扁平 KV 映射，不是 {"key":..,"value":..}
curl -X PUT http://127.0.0.1:21380/api/v1/config \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"node_distribute_filter":"Region == \"CN\" || Latency > 800"}'
# 保存后由 core 异步刷新评分或 debounce 重建缓存，无需重启 core
```

## API 与权限

| 身份 | 凭据 | 可访问范围 |
| --- | --- | --- |
| 终端用户 | 无 | `/health`、登录和刷新。 |
| 终端用户 | 订阅 token | `/clash`、`/singbox`、`/base64`；通过 `?token=<token>` 查询参数或 `Authorization: Bearer <token>` 携带。`subscribe_token` 非空时必须提供且匹配，否则返回 401；留空时默认返回 401（`auth.subscribe_require_token` 默认 true）；仅显式设为 false 才允许匿名访问。 |
| 管理员 | access JWT | 全部管理 API。 |
| Paily Fetch / 源提交器 | `service_secret` | `/api/v1/fetch/*` 与 `POST /api/v1/sources`。 |
| Paily 测活后端 | 专用测活密钥或 `service_secret` | `/api/v1/check/*`。专用密钥对应配置的 tag；`service_secret` 使用 `default` tag。 |

`POST /api/v1/sources` 同时允许管理员 JWT 与 `service_secret`，用于管理界面手工建源和源提交器自动提交。其他普通管理资源不接受 `service_secret`。

### 测活请求的空结果与错误

`POST /api/v1/check/results` 每轮使用独立的 `X-Check-Run-Id`（UUID），同一轮重试复用。入库失败返回 500；已提交的重复轮次返回 200；正常提交或无有效节点返回 204。评分和缓存刷新异步完成。缺少测量字段或同轮重复提交同一节点返回 400。

订阅鉴权配置暂时无法读取时，服务返回 503，不等同于已明确设置空令牌。格式配置读取失败不会用默认模板替换管理页内容。

急测队列最多容纳 2000 个节点。导入和入队先回收租约已结束或没有租约的失效任务，保留租约中的任务。导入按旧队列原顺序填补剩余空位，跳过重复、全零、已归档和不存在的节点，超出容量的旧任务不导入。

`POST /api/v1/check/urgent` 返回新增数 `queued`、当前可领取数 `pending`、占用位置数 `total` 以及跳过的失效节点数 `skipped_inactive`。占用位置包含仍有租约和暂缓的任务。`capped_at_max_queue` 按占用位置判断，重复请求同一活跃节点只更新任务版本。运行状态的 `urgent_ready` 与待领数同口径，入队后才耗尽当日配额的节点也会从待领数中扣除。

`GET /api/v1/check/pending` 返回当前可领取数，不含未到期的租约和暂缓任务。`GET /api/v1/check/nodes?mode=urgent` 必须携带 `X-Check-Run-Id` 和 `X-Check-Lease-Minutes`（1–1440，另留 1 分钟余量）。重试领取复用同一 ID。上报须携带原 ID、同一测点身份及 `X-Check-Urgent: 1`。仅确认已入库节点；未交回的任务在租约到期后重新可领，部分提交时遗漏的节点暂缓一分钟。已知节点的结果必须全部属于本轮、本测点的有效租约。混入未领取、过期或被替换的节点会整批回滚并返回 409，可纠正后用原轮次 ID 重试。队列读取或领取失败返回 500，常规拉取不消费急测任务。

升级时暂停旧 Checker，备份数据库，先升级 Core 再启动配套 Checker。旧 `check_urgent_ids` 会迁入任务表，不能混跑新旧版本。若回退版本，先排空未完成工作，并保留数据库备份；仅回退二进制不会逆转队列迁移。已提交但未完成的轮次启动时及每分钟重试；重试不重复推进熔断计数。处理完成表示已请求刷新缓存，不等于已发布新快照。

清理和判死需要可靠的时间窗口。读取失败或保留期格式无效时，跳过相应操作；缓存重建所需的配置或批次读取失败时，继续提供上一份快照。路径覆盖率的查询失败返回 500，不将错误显示为零轮记录。

账号健康检查仅在确实没有对应账号时返回 404；读取账号、配额或健康门槛失败时返回 500，不覆盖上次健康状态。配额刷新读取失败不会被认作额度恢复。

### 可观测接口

节点列表、详情、检查历史和筛选按实际检查时间选择最新记录。时间相同的记录取较大 ID。分组统计仍按各自的标签、来源和路径条件筛选候选。SQLite 保留原始历史时间及偏移，在比较时换算到 UTC，七天健康统计按 UTC 小时分桶。

下列只读接口需要管理员 JWT。支持 `hours` 的接口使用查询时间窗。`/health` 公开无鉴权，进程存活且数据库 ping（2 秒超时）成功才返回 200，数据库不可达返回 503。

`GET /api/v1/observability/pipeline` 返回 `as_of`、`activity`（最近成功抓取、轮次提交、派生处理完成时间、积压和最早等待时间）及 `cache`（本进程快照版本、成功/失败时间、连续失败次数、过期标志、全局缓存条目数和各格式上次成功生成的条目数）。没有生成样本不表示零条目。条目数反映生成结果，不保证网络可达。未成功构建、连续失败或距上次成功超过 12 小时标记为过期；失败保留旧快照，单次触发最多尝试 4 次。

| 接口 | 返回 |
| --- | --- |
| `GET /api/v1/observability/fail-reasons?hours=` | 窗口内判死记录按 `fail_reason` 聚合的数量与占比，空原因归为 `unknown`。 |
| `GET /api/v1/observability/health-trend?hours=` | 每轮测活的节点总数、存活数、存活率、存活节点延迟 P50，按时间正序。 |
| `GET /api/v1/observability/paths?hours=` | 节点路径观测、region source、稳定性和能力证据。 |
| `GET /api/v1/observability/path-coverage` | alive 池中已验证、失败、未验证和可分发节点的覆盖统计。 |

健康趋势先取窗口内**最新** 200 轮再正序输出，因此长窗口（如 30 天）不会因为截断而丢掉最近的数据。节点总数按实际写入的初筛记录统计，与存活数同口径。

读取配置时请保留响应的 `ETag`，保存时用 `If-Match` 传回该版本，避免覆盖其他窗口的修改。收到 `409` 后应重新读取、核对差异再保存。配置成功后评分和缓存按类型异步刷新，无需重启。

格式编辑器的 `GET /api/v1/format-configs/{format}` 在尚未保存过配置时也会为默认模板返回版本。两个窗口同时首次保存时，携带旧版本的请求不能覆盖先写入的配置。未携带 `If-Match` 的旧客户端仍按最后一次写入生效。

生成路由的接口定义见 [`../api/openapi/spec.yaml`](../api/openapi/spec.yaml)；另有 27 条手写路由不在 spec 内，清单见 [README 开发一节](../README.md#开发)。
