package model

// ConfigDocs is the one-line help shown under each setting on the runtime
// configuration page. syncConfigDocs copies it into configs.description on
// startup, so the text is also queryable from SQL.
//
// Keep each entry to one line: the page has room for what a key does, not for
// how it was tuned. Why a default is the number it is lives in the comment
// under the table.
var ConfigDocs = map[string]string{
	"cf_account_min_alive":             "账号存活节点低于该值时的处理门槛",
	"cf_exhausted_ids":                 "额度已耗尽的 CF 账号 id(逗号分隔, 系统维护)",
	"cf_exhausted_day":                 "耗尽名单对应的 UTC 日期, 过期名单不生效(系统维护)",
	"cf_module":                        "CF 账号模块元数据(系统维护)",
	"cf_per_worker_max":                "同一个 Worker 最多分发几个入口",
	"cf_retest_ids":                    "刚离开耗尽名单、待全量重测的账号(系统维护)",
	"cf_retest_generations":            "重测队列的账号恢复代次(系统维护)",
	"cf_exhausted_state":               "账号最近一次有效额度读数的耗尽状态(系统维护)",
	"check_dead_probation_hours":       "新节点死后的观察期(小时), 期内失败会重测",
	"check_rep_min_group":              "组内节点数不超过该值时全部探测, 超过则抽样",
	"check_rep_per_server":             "每个 egress 组每轮探测的代表数，最少 1 个",
	"check_run_history_days":           "检查运行历史保留天数，0=不清理",
	"check_speed_group_top":            "每个 egress 组只对分数最高的几个节点测速",
	"check_speed_refresh_hours":        "测速有效期(小时)",
	"check_unverified_min_score_pct":   "无通路判定的节点纳入探测的最低分(百分比), 0=关闭",
	"cleanup_interval_minutes":         "清理任务间隔(分钟)",
	"dead_latency_ms":                  "旧兼容键，初筛阈值由 Checker 配置控制",
	"default_sponsor_text":             "未匹配到 sponsor 时的默认文案(空=不加)",
	"dist_allow_paid_selfsigned":       "1=允许分发付费源的自签证书节点",
	"dist_allow_plaintext":             "1=允许分发无 TLS 的明文节点",
	"dist_cf_port_variants":            "自建 Worker 的备用端口(逗号分隔, 空=关闭)",
	"dist_dedupe_same_server":          "1=同一 server 只保留一个节点",
	"dist_max_nodes":                   "单次订阅最多输出的节点数",
	"dist_other_fallback_min":          "第三方节点不足时的兜底分数线",
	"dist_other_min_score":             "第三方节点的分发分数线",
	"dist_per_path_max":                "同一 (服务器, 路径) 最多分发几个节点",
	"dist_profile_update_interval":     "订阅建议的客户端更新间隔(小时)",
	"dist_region_other_max":            "每个地区非 CF 节点的分发上限",
	"dist_require_ipv4":                "1=只分发有 IPv4 的节点",
	"dist_require_path_ok":             "1=剔除数据通路已验证失败的节点, 未验证的保留",
	"dist_selfbuilt_min_score":         "自建节点的分发分数线",
	"dist_selfsigned_fallback":         "自签节点不足时的补法: short=补满, empty=只补空白地区, none=不补",
	"dist_smart_regions":               "启用智能负载均衡的地区列表(逗号分隔)",
	"dist_smart_snis":                  "智能分组按 SNI 聚合的域名列表(逗号分隔)",
	"distribute_per_egress_max":        "同一出口最多分发几个节点",
	"ech_enabled":                      "1=对符合条件的节点启用 ECH",
	"extaccess_public_host":            "订阅的公网域名(在「外网访问」里修改)",
	"fetch_dead_window_days":           "抓取失效判定窗口(天)，0=关闭",
	"fetch_history_window_days":        "抓取历史保留天数，0=不清理",
	"filename_base64":                  "base64 格式订阅下载时的文件名",
	"filename_clash":                   "clash 格式订阅下载时的文件名",
	"filename_singbox":                 "singbox 格式订阅下载时的文件名",
	"grade_a_min":                      "A 级最低分",
	"grade_b_min":                      "B 级最低分",
	"grade_c_min":                      "C 级最低分",
	"grade_fail_cost_ms":               "一次失败折算成多少毫秒延迟, 计入有效延迟",
	"grade_jitter_weight":              "抖动在有效延迟里的权重倍数",
	"grade_s_min":                      "S 级最低分",
	"ingress_backlog_hard":             "入库积压硬阈值, 超过则暂停该源",
	"ingress_backlog_hard_cap":         "硬阈值下每轮最多放行几个新节点",
	"ingress_backlog_soft":             "入库积压软阈值, 超过则限流",
	"ingress_backlog_soft_cap":         "软阈值下每轮最多放行几个新节点",
	"ingress_max_new_per_source":       "单个源每轮最多入库几个新节点",
	"ingress_max_per_endpoint":         "同一端点(server)每轮最多入库几个新节点",
	"ingress_zero_yield_quota":         "连续这么多轮无存活节点则降低该协议优先级",
	"node_alive_check_window_minutes":  "从最新测量回看至多 3 票（分钟），0=只看本次提交",
	"node_alive_sparse_hours":          "主窗口仅 1 票时，最多回看多久补 1 票（小时），0=不补",
	"node_dead_retention_days":         "死节点保留天数, 超过则归档",
	"node_dead_window_days":            "测活失效判定窗口(天)，0=关闭",
	"node_distribute_filter":           "分发过滤表达式(expr-lang 语法), 返回 true 的节点不作为出口进订阅; 例外: 带凭据的 CN http/socks5 节点仍可作链路入口(中继), 除非开启硬封禁",
	"node_distribute_filter_hard_ban":  "1/true 时分发过滤命中全角色排除(连链路入口也不保留); 默认关",
	"node_exhausted_archive_hours":     "CF 账号额度耗尽后其节点多久归档(小时)",
	"node_exhausted_min_checks":        "额度耗尽节点归档前至少要被测几次",
	"node_max_stale_hours":             "超过该小时数未探测的节点不再分发, 0=关闭",
	"node_name_template":               "节点命名模板(expr-lang 表达式)",
	"node_never_alive_min_checks":      "从未存活节点归档前至少要被测几次(0=不按次数)",
	"node_never_alive_retention_days":  "从未存活节点保留天数(0=不归档)",
	"priority_ratio":                   "高优先级源的分发占比(当前未生效)",
	"score_curve":                      "延迟到分数的曲线: exp=指数衰减, log=对数衰减",
	"score_decay_alpha":                "EWMA 衰减系数, 越大越看重新观测",
	"score_history_since":              "评分历史重算的起始时间",
	"score_jitter_linear_threshold_ms": "线性曲线下抖动超过该值(ms)才开始扣分",
	"score_latency_curve_k":            "延迟曲线的陡峭度, 越大则延迟稍高就掉分越快",
	"score_max_jitter_ms":              "抖动扣分的上限(ms)",
	"score_max_latency_ms":             "延迟扣分的上限(ms)",
	"score_jitter_aggregate":           "抖动聚合方式: median(抗离群,默认) | mean(旧EWMA均值)",
	"score_speed_anchor_kbps":          "速度倍率的上锚点(kbps), 达到时倍率约为 lo+spread, 可能高于 mult_max; 须 > 中性点",
	"score_speed_mult_max":             "用于计算 spread 的参数; spread = mult_max - mult_min, 非实际倍率上限",
	"score_speed_mult_min":             "用于计算 spread 的参数; spread = mult_max - mult_min, 非实际倍率下限",
	"score_speed_neutral_kbps":         "速度倍率的中性点(kbps), 该速度对应倍率 1.0; 须 >= 不可用阈值且 < 上锚点",
	"score_speed_unusable_kbps":        "低于该速度(kbps)视为不可用, 分数直接归零(倍率 0); 须 <= 中性点, 否则未测速节点全归零",
	"score_speed_gate_kbps":            "速度门控阈值(kbps), 低于此值倍率额外打折; 须 > 不可用阈值或 0=关闭",
	"score_speed_gate_penalty":         "门控折扣系数, 0.75 即打 75 折",
	"score_unmeasured_max":             "未测速节点的分数上限。0.84 略低于 S 级阈值, 表示「没有速度证据就不进最高档」: 2026-12-07 实测 11 个从未测速的节点拿到 S 级, 其中 2 个还带着空的速度标签进了订阅。0=关闭",
	"score_weight_latency":             "延迟在总分里的权重",
	"score_weight_speed":               "旧兼容键：速度已改为倍率，不再生效",
	"score_weight_stability":           "稳定性(抖动+失败)在总分里的权重",
	"subscribe_token":                  "订阅访问令牌, 泄露等于泄露整个订阅",
	"warp_config":                      "WARP 出站配置(JSON)",
	"warp_enabled":                     "1=启用 WARP 出站",
	"warp_name":                        "WARP 出站节点名",
}

// Why some defaults are what they are. The numbers were measured on one
// deployment and are kept so the next retune starts from evidence.
//
//   - check_unverified_min_score_pct=70: on 2026-12-05 the lowest score among
//     unverified nodes in the subscription was 0.734. The 0.35 distribution
//     floor would have forced 229 more nodes into probing, +45% for nothing.
//   - node_max_stale_hours=12: on 2026-11-25, 61 of 256 nodes were older than
//     12 h. Two of them still carried an S grade at 0.86 while no longer
//     reaching the Worker.
//   - score_speed_neutral_kbps=1500, up from 500: with the pool median as the
//     anchor, half the pool sat above 1.0 and a 741 kbps node earned a 1.027
//     bonus. 22 nodes under 1.5 MB/s scored 0.70 or more and took slots.
//   - score_speed_gate_kbps=8000: on 2026-12-06, over 872 alive nodes, the gate
//     took grade S from 169 to 101 nodes while its throughput median rose from
//     10.2 to 51.1 Mbps. 8000 keeps a 1 MB/s node above the 0.70 floor.
