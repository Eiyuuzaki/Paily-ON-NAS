# AGENTS.md — paily 后端业务规则

> 作用域：paily-core-fork/（前端在其 ui/）。根 AGENTS.md 的禁令同样适用，本文件只补后端业务与并发实现规则。

## 4. 业务约定

- 来源优先级：0=公益 / 1=机场 / 2=最高；机场自动识别仅在 subscription-userinfo 头存在时触发
- ServiceBearer 能建不能删（DELETE 需 AdminJWT）
- type=node 源：content 就是节点清单（外部爬虫对接标准姿势）
- **非 CF 自建源必须同步加一条 `sponsors`**（12-07）：前端「自建出口」页 = `ui/src/pages/Sponsors.vue`，
  **读 sponsors 表（不是 sources）**；`filter_expr` 匹配节点、`text` 作为节点名后缀
  （`defaultTemplate` 末尾 `+ " ["+node.sponsor+"]"`）。只把 `sources.origin` 设为 self-built
  **不会产生任何名字标识**，用户认不出哪些是自己的。CF 系自建（cf-tg*/cf-entry-*/cf-hkg-*/cf-grp-*）除外。
- **热表禁相关子查询**：WHERE ts=(SELECT MAX...) 按行重算 5.9s → GROUP BY MAX + JOIN 150ms（39 倍）
- 计数器存**增量**不存累计（源头重启归零不失真）
- **共享度高的源必须按唯一节点去重**；样本 <30 不下结论
- **region 字段来自 GeoIP 实测**（checker 内置 enrichRegionGeoIP），不按 IP 首段猜。
  ⚠️ **但对「域名/反代/CDN 入口」的节点不可信**（11-11 实证）：native_api 失败时 fallback 到 node_mmdb_fallback.go → 得到的是【入口 IP】归属。实证 hidencloud 出口 US Boydton，region 却被标 DE（入口在 Hetzner DE），面板「乱跳」即此。修法：fallback 留空，或按 region_source 区分 native(出口实测)/inlet(入口猜测)，分发只认 native。
- **⚠️ 源内新节点必须排在 content 最前面**（11-23 实证）：`internal/node.gateIncoming` **顺序敏感**——
  已存在的 hash 先放行，**新条目按列表顺序**吃 `ingress_zero_yield_quota`（默认 20）与
  `ingress_max_per_endpoint`（默认 3）的配额，排在末尾的新节点被静默丢弃
  （实测日志 `in=200 kept=158 protocol_quota=41`）。priority 0 的源另受
  `ingress_max_new_per_source`（默认 40）限制，priority>0 自建源豁免该项但**不豁免前两项**
- **测试夹具禁止写真实域名**（12-13）：`*_test.go`、示例配置和文档示例里的 `*.pages.dev` / `*.workers.dev` 只能用 `example` 中性名（`dcf1-example.pages.dev`、`dcf1.example.workers.dev`）；现役入口域名只允许出现在数据库 `cf_accounts.node_hosts` 与运维脚本，写进公开仓库后即使改名完成，历史仍会长期暴露。
- **CF 号 health 是派生量，不是探测结果**（11-23 落地）：`cf_accounts.health` 由 `internal/cfhealth`
  从节点池聚合（`archived_at IS NULL AND (server LIKE ? OR raw LIKE ?)`，与 `Summary` 同口径；
  只匹配 `raw` 会漏掉域名入口节点）。**checker 每轮结束自动刷新**（`PostResults` Phase 4，
  纯本地 SQL、零 Worker 配额），面板不再依赖有人按「探活」；`total=0` → `unknown`
  （未投产的备用号不是故障）。⚠️ 自动刷新路径 11-23 部署后尚未观测到自然轮次 → **待验证**；
  手工 `POST /api/v1/cf/accounts/:id/check` 已验证（C: 451/466 degraded；D: 0/0 unknown）。

---


