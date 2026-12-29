# Paily ON NAS

<p align="center">
  <img src=".github/assets/hero.png" alt="Paily ON NAS — 自托管的节点聚合与分发中枢" width="100%">
</p>

> **把一台闲置的 NAS，变成你自己的节点聚合中枢。**

在 NAS 上自建节点聚合与订阅分发平台：抓取公开订阅源 → 去重 → 测活 → 评分 →
生成 Clash / Sing-box / Base64 订阅。

![Platform](https://img.shields.io/badge/platform-linux%2Farm64-blue)
![Go](https://img.shields.io/badge/Go-1.26%2B-00ADD8)
![License](https://img.shields.io/badge/license-AGPL--3.0-orange)

---

## 特色

- 🧩 **彻底自包含** —— 内联了上游已归档的依赖，不再依赖任何会消失的外部仓库
- ⚖️ **机场优先** —— 按优先级分配订阅名额，付费机场不会被海量免费节点稀释
- 💰 **额度可视** —— 自动读取机场额度与到期日，带额度头的机场自动识别
- 🏷️ **来源分层** —— 六类来源（自建 / 付费机场 / 公益机场 / 免费一手 / 聚合器 / 打野），
  节点名直接带标签（`[付费]` `[一手]` `[聚合]` …），订阅里就能看出一颗节点是「根」还是「枝」
- 🔍 **失败原因诊断** —— 判死不再只有「-1」，而是区分超时、拒绝连接、DNS 失败、
  TLS 握手失败、连接重置等，**知道节点死于什么**，而不是只知道它死了
- 📈 **可观测面板** —— 内置失败原因分布与池子健康趋势（每轮存活率 / P50 延迟），
  跟着时间轴看池子是在变好还是变坏
- 🚦 **入池闸门** —— 批内去重 + 同端点上限 + 零产出协议配额 + 已归档拦截，
  免费源反复重发的死节点进不来
- 🗄️ **软归档** —— 从未通过任何一次测活的节点自动退休但保留行，
  唯一索引继续拦住它们回流，不会「删了又被拉回来」的死循环
- 📊 **存活透明** —— 每个来源显示「存活 / 当前关联」，最近成功抓取数单列展示
- 🎨 **Material Design 3** —— 明暗双主题，桌面可折叠侧栏，手机自适应
- 🎯 **表达式筛选** —— 按延迟、地区、评分、来源类型任意组合过滤，实时预览
- 📈 **订阅用量增量** —— 按当前来源优先级展示订阅源上报的用量增量，
  支持按今天 / 近 7 天 / 近 30 天 / 全部查看，重启不丢历史
- 🌍 **出口实测地区** —— 地区按节点**真实出口 IP** 判定（`native_egress`），并区分「出口实测 / 入口猜测」来源，
  避免 CDN/反代入口把国家标错；空白地区会按出口 IP 自动回填
- 🧭 **分区分源配额** —— 每地区按「CF 每 Worker ≤4 + 非 CF ≤16」配额取点，保持地区与入口 IP 多样性，
  不被单一后端刷屏；地区成块、按质量排序（节点多 + 分数高的靠前），区内按分数，好用的在前；
  配额与自签 / 明文策略均可在 Web「配置」页实时调整
- 🛡️ **安全分发** —— 默认排除明文 HTTP/SOCKS；开启 `dist_allow_plaintext` 并二次确认后，明文节点进入 Clash / Sing-box / Base64 订阅；自签节点只在安全节点不足时按来源策略补齐
  （付费 / 最高来源优先，可自签），其余默认排除
- ☁️ **Cloudflare 号池** —— 内置 `/cf` 号池管理：多账号 CRUD、服务端探活、每号独立 Analytics Token、
  每日 Workers 调用量水位（避免超额 429）
- 🧪 **更稳的测活** —— IPv6 入口节点自动回退 IPv4 拨号（与分发地址一致，避免 v6 误判死）；
  探测目标多目标兜底（Cloudflare → Apple → gstatic），夜间单一目标被封也不会误杀

---

## ⚠️ 免责声明

> [!WARNING]
> **本项目仅供个人学习、技术研究与自用实验。**
> **严禁用于任何商业用途，或对外提供服务。**

<br>

> [!CAUTION]
> **订阅接口默认无任何认证** —— 任何能访问到端口的人都能拿到全部订阅内容。
> 请只在本地内网使用，**绝不要做公网端口映射**。

<br>

| | 你需要知道的 |
| :-- | :-- |
| **不提供节点** | 所有节点来自互联网公开的第三方订阅源，合法性、安全性与可用性由源方负责。本项目只做聚合、去重、测活与格式转换。 |
| **责任自负** | 请自行了解并遵守所在地关于网络访问、电信业务经营、计算机信息系统安全的法律法规。因使用本项目产生的一切后果由使用者承担。 |
| **无担保** | 按「现状」提供，可能造成数据丢失、服务异常、设备负载升高、账号被封禁等风险。 |
| **非官方分支** | 基于已归档的上游代码改造，与原作者无隶属关系。 |

> **这是技术学习项目，不是翻墙工具，更不是可以拿来运营的服务。**

完整条款见 **[docs/disclaimer.md](docs/disclaimer.md)** —— 不同意其中任何一条，请立即停止使用并删除本项目全部文件。

---

## 它做什么

```text
   订阅源 / 节点（自建·机场·一手·聚合·打野）
        │
        ▼
   抓取 ──→ 入池闸门 ──→ 测活 ──→ 评分 ──→ 分发
  （解析）  （去重/配额/归档拦截）（初筛+复筛,记失败原因）（EWMA, 时间衰减）（三种格式）
        │                                                    │
        │                                                    ▼
        │                                            /clash  /singbox  /base64
        ▼
   可观测：失败原因分布 · 池子健康趋势（存活率 / P50 延迟）
```

平台由四个服务组成，**通过 HTTP API 通信，没有代码级依赖**：

| 服务 | 职责 | 是否在本仓库 |
| --- | --- | --- |
| `paily-core` | 源库、节点池、去重、存活判定、评分、分发、管理 API | ✅ 就是本仓库 |
| `paily-fetch` | 下载订阅、解析、校验、上报 | 库代码已内联；服务需单独运行 |
| `paily-check` | 初筛与复筛 | 二进制在 Release，需单独运行 |
| `paily-ui` | Web 管理界面 | ✅ 源码在 `ui/` |

> `third_party/` 里内联的是 `paily-fetch` 的**库代码**（格式生成、节点模型）。
> 真正执行抓取的服务和二进制不在本仓库，编译期不依赖它，但**运行期需要**。

---

## 分发规则

选点（每次请求都按当前存活池实时计算）：

| 维度 | 规则 |
| --- | --- |
| 地区配额 | 每个地区：**CF 每 Worker ≤ 4 个**（`cf_per_worker_max`）+ **非 CF ≤ 16 个**（`dist_region_other_max`） |
| 来源优先 | 付费机场 / 最高来源 > 公益机场 > 免费一手 / 聚合 |
| 安全 | 默认排除明文 HTTP/SOCKS；开启 `dist_allow_plaintext` 并二次确认后，明文节点进入 Clash / Sing-box / Base64 订阅；自签节点仅在安全节点不足时按来源策略补齐（付费/最高来源可自签） |
| 地区 | 无地区 / UN 的节点不进（保证每条都有国旗地区） |
| 排序 | 地区成块 → 地区按「节点数 × 质量（总分）」降序 → 区内按分数降序，好用的在前 |

> 旧的 `?preset=` 地区策略已被上面的「分区分源配额」取代，参数仍接受但不再改变选点；`?tag=` 仍可按测活视角过滤。
>
> 以上规则均可在 Web 管理界面「配置」页实时调整（无需重启）：`cf_per_worker_max` / `dist_region_other_max` / `dist_allow_paid_selfsigned` / `dist_selfsigned_fallback` / `dist_allow_plaintext`。明文代理默认关闭，开启会弹二次确认警告。

---

## 快速开始

```bash
# 1. 准备配置
cp .env.example .env
cp etc/core.yaml.example  etc/core.yaml
cp etc/check.yaml.example etc/check.yaml

# 2. 生成密钥，填入 .env（替换 CHANGE_ME_*；按行尾注释写入对应键）
openssl rand -hex 16   # POSTGRES_PASSWORD
openssl rand -hex 16   # PAILY_ADMIN_PASSWORD
openssl rand -hex 24   # PAILY_SERVICE_SECRET
openssl rand -hex 32   # PAILY_JWT_SECRET
openssl rand -hex 24   # PAILY_AUTH_SUBSCRIBE_TOKEN（必填，未设 compose 拒绝启动）
# 测活后端密钥单独生成，并把同一个值写入下面两份 YAML 的对应字段：
#   etc/core.yaml  -> checkers[0].secret
#   etc/check.yaml -> core.secret
echo "CHECKER_SECRET_VALUE=$(openssl rand -hex 24)"

# 3. 下载三个二进制到 bin/（按架构选，见 Releases 页面）
#    bin/paily-core   bin/paily-fetch   bin/paily-check
#    core 是中枢，缺它时 compose 里的 core 服务无法启动。
chmod +x bin/paily-core bin/paily-fetch bin/paily-check

# 4. 启动
docker compose up -d
```

> **两处测活密钥必须一致**
> 同一个随机值必须同时写进 `etc/core.yaml` 的 `checkers[0].secret` 与
> `etc/check.yaml` 的 `core.secret`。`.env` 里的 `CHECKER_SECRET` 不会传给这两个服务，
> 不要把它当作配置来源。`checkers` 是列表，viper 无法用环境变量覆盖。
> 两处不一致的表现是测活服务一直 401。

**订阅地址**

```
http://<NAS-IP>:21380/clash?token=<token>      Clash / mihomo
http://<NAS-IP>:21380/singbox?token=<token>    Sing-box
http://<NAS-IP>:21380/base64?token=<token>     通用 Base64
```

以上地址适用于直连 Core（端口随 `.env` 的 `CORE_PORT`）。若 `CORE_BIND` 是回环地址或 `localhost`，面板默认通过 UI 反代生成链接；填具体 LAN IP 时直连链接携带该 IP。可用 `PAILY_SERVER_LAN_VIA_UI` 强制选择链接方式。收紧暴露面时 `CORE_BIND` 与 `UI_BIND` 一起设（ui 反代同一套管理/订阅面），详见[配置说明](docs/configuration-and-api.md)。

首次快照完成前订阅接口返回 HTTP 503，请保留当前订阅，按 `Retry-After` 提示稍后重试。后续刷新失败时继续提供上一次成功生成的快照。

可选参数：`?tag=local`（测活视角）。地区策略已由「分区分源配额」取代，`?preset=` 参数保留但不再改变选点。

> ⚠️ **订阅必须带订阅 token**（`?token=` 或 `Authorization: Bearer`），token 存 `configs.subscribe_token`，
> 可在管理界面轮换。compose 部署强制在 `.env` 设置 `PAILY_AUTH_SUBSCRIBE_TOKEN`（未设拒绝启动），
> 且库内 token 为空时订阅返回 401，不无鉴权放行。升级旧部署：`.env` 新增该值——数据库已有 token 时
> 填面板现值（或在面板轮换成 `.env` 的值）；库内为空时先在管理界面设置 token。请只在内网使用，
> **不要做公网端口映射**。

**管理界面**（可选）

发布 bundle 已包含预构建的 `ui/dist`，无需构建，直接启动并访问：

```bash
docker compose --profile ui up -d
# 访问 http://<NAS-IP>:21381
```

> clone 部署时 `ui/dist/` 不入 git，需先运行 `cd ui && npm ci && npm run build && cd ..`，再启动 UI。需要 Node.js ≥ 22.15（见 `ui/package.json` 的 `engines`）。

**常用运维命令**

```bash
docker compose ps                      # 状态
docker compose logs -f core            # 主服务日志
docker compose logs -f fetch           # 抓取日志（每轮打印各源结果）
docker compose logs -f check           # 测活日志（有进度条）

docker compose restart fetch           # 立刻触发一轮抓取
docker compose restart check           # 立刻触发一轮测活
docker compose restart core            # 改了运行时配置后重启重建缓存

# 备份数据库
(
  set -o pipefail
  backup="paily-$(date +%F).sql.gz"
  if [ -e "$backup" ]; then
    echo "当天备份已存在，不覆盖：$backup" >&2
    exit 1
  fi
  tmp="$(mktemp "${backup}.tmp.XXXXXX")" || {
    echo "无法创建备份临时文件" >&2
    exit 1
  }
  trap 'rm -f "$tmp"' EXIT
  if docker compose exec -T postgres pg_dump -U paily paily | gzip > "$tmp"; then
    if ln "$tmp" "$backup"; then
      rm -f "$tmp"
      trap - EXIT
    else
      echo "备份文件已存在或发布失败：$backup" >&2
      exit 1
    fi
  else
    echo "数据库备份失败" >&2
    exit 1
  fi
)

docker compose down                    # 停止（保留数据）
docker compose down && rm -rf data/    # 彻底重置（连数据库一起删）
```

---

## 文档

| 文档 | 内容 |
| --- | --- |
| [相对上游的改动](docs/changes-vs-upstream.md) | 死依赖、延迟筛选、优先级、流量统计、MD3 界面 |
| [构建与部署](docs/build-and-deploy.md) | 手动构建、交叉编译、目录结构、踩坑记录 |
| [配置与 API](docs/configuration-and-api.md) | 环境变量、运行时配置、**筛选表达式**、接口权限、测活空结果与错误 |
| [免责声明](docs/disclaimer.md) | 完整法律条款 |
| [源管理](docs/source-management.md) | 订阅源格式、六类来源分层、去重、失效判定 |
| [节点池](docs/node-pool.md) | 去重策略、入池闸门、软归档、多对多关联 |
| [评分机制](docs/scoring.md) | EWMA、延迟曲线、等级划分、失败原因分类 |
| [分发策略](docs/distribution.md) | 地区选择、优先级占比、命名模板 |
| [模板](docs/templates.md) | Clash / Sing-box 配置模板 |
| [自动化路线](docs/automation-roadmap.md) | 待实现能力 |

---

## 平台支持

| 平台 | 支持 | 说明 |
| --- | --- | --- |
| **`linux/arm64`** | ✅ **主要目标** | 群晖、威联通、fnOS、极空间等主流 NAS；树莓派 4/5 |
| `linux/armv7` | ✅ 支持 | 32 位 ARM 老设备（测活并发要调低） |
| `linux/amd64` | ✅ 支持 | x86 NAS / 服务器 / 软路由 |
| `darwin-arm64` / `darwin-amd64` | ✅ 支持 | macOS，适合本地调试 |

> **x86 用户**：默认参数按 ARM NAS（8 核 / 7.6 GB）调优。x86 可把
> `INITIAL_CONCURRENCY` 提到 128~256、`FETCH_CONCURRENCY` 提到 32，
> 但 **`ulimits.nofile` 千万别调低**，这是硬性要求。

> **为什么抓取 3 小时、测活 2 小时？** 免费源本身就是几小时到一天才更新，
> 抓太勤没收益；而测活每轮要对上千节点发起 TCP 连接，在家宽上过于频繁可能
> 引起 ISP 侧异常。

---

## 常见问题

<details>
<summary><b>paily-fetch 报 `lookup core: no such host`</b></summary>

容器网络分裂。常见原因：改过 `docker-compose.yml` 里的 `name:` 字段，
导致新老容器在不同网络里。

```bash
docker compose down
docker network ls | grep paily
# 删除残留网络后重新 up
docker compose up -d
```

另外**不要给 core/check/postgres 配自定义 `dns:`**，那会破坏 Docker 内嵌 DNS 的服务名解析；compose 里仅 `fetch` 有意配公共 DNS 绕订阅域名解析超时，不要照搬也不要随手删。
</details>

<details>
<summary><b>订阅能打开但一个节点都没有</b></summary>

按顺序排查：

1. **节点池是空的** —— 管理界面看「节点总数」，如果为 0，说明抓取还没跑。
2. **全部节点已死** —— 看「存活节点」。免费节点存活率低到 2% 是常态。
3. **分发过滤器把所有节点排除了** —— 检查运行时配置 `node_distribute_filter`，
   这个表达式**返回 `true` 的节点会被排除**。
4. **测活还没跑过** —— 刚部署时节点都是 `alive=false`，等一轮测活（默认 2 小时）
   或临时把 `CHECK_CRON` 改小。

   > ⚠️ `CHECK_CRON` 是**六字段** cron（秒 分 时 日 月 周）。`*/N` 必须放在
   > **第 3 段（时）**才是「每 N 小时」；放在第 2 段（分）会变成「每 N 分钟」。
   > 想改成「每 30 分钟一次」应写 `0 */30 * * * *`；想改成「每 2 小时一次」
   > 应写 `0 0 */2 * * *`。**不要凭直觉把 `*/N` 往前挪一位。**
</details>

<details>
<summary><b>测活进度卡住不动、CPU 掉到 0%</b></summary>

文件描述符耗尽。容器默认 `ulimit nofile` 只有 1024，并发一高就会撞上。

本项目已在 `docker-compose.yml` 里把 `check` 服务的 `nofile` 提到 65536，
**不要调低也不要删**。ARM 上实测 128 并发就会触发。
</details>

<details>
<summary><b>客户端导入报 FormatException</b></summary>

Base64 订阅被加了换行或多余字符。确认用 `/base64` 而不是 `/clash`，
并且客户端支持对应格式。
</details>

<details>
<summary><b>compose 建网络失败（网段冲突 / IPv6 受限）</b></summary>

固定网段 `172.20.0.0/16` + `fd00:beef:10::/64` 与宿主既有网段冲突、
或宿主 Docker IPv6 受限时整栈起不来。换网段要三处同步（subnet、ui
静态 IP、`PAILY_SERVER_TRUSTED_PROXIES`）；关 IPv6 的 override 写法见
[构建与部署 · 网络排查](docs/build-and-deploy.md)。
</details>

---

## 开发

接口以 **spec-first** 为主：`api/openapi/spec.yaml` 是生成路由的契约来源，
服务端代码由 `oapi-codegen` 生成。**但 spec 不是全部接口的清单**：下列 27 条
手写路由注册在 `cmd/server/main.go`，不在 spec 内（改动时同步更新本清单）：

- CF 模块（13，管理员 JWT）：`GET /api/v1/cf/module`、`GET /api/v1/cf/summary`、
  `POST /api/v1/cf/accounts/:id/token`、`GET /api/v1/cf/accounts/:id/usage`、
  `POST /api/v1/cf/selfcheck`、`GET /api/v1/cf/accounts/:id/token`、
  `POST /api/v1/cf/module/activate`、`POST /api/v1/cf/module/deactivate`、
  `GET /api/v1/cf/accounts`、`POST /api/v1/cf/accounts`、`PUT /api/v1/cf/accounts/:id`、
  `DELETE /api/v1/cf/accounts/:id`、`POST /api/v1/cf/accounts/:id/check`
- 外部访问（5，管理员 JWT）：`GET /api/v1/extaccess`、`PUT /api/v1/extaccess/token`、
  `POST /api/v1/extaccess/token/rotate`、`PUT /api/v1/extaccess/host`、`POST /api/v1/extaccess/test`
- 急测与配置说明（3）：`POST /api/v1/check/urgent`（管理员 JWT 或 service_secret）、
  `GET /api/v1/check/pending`（测活密钥）、`GET /api/v1/config/docs`（管理员 JWT）
- 健康与可观测（6）：`GET /health`（公开）、`GET /api/v1/traffic/stats`、
  `GET /api/v1/observability/fail-reasons`、`GET /api/v1/observability/path-coverage`、
  `GET /api/v1/observability/consistency`、`GET /api/v1/observability/health-trend`（后五条管理员 JWT）

```bash
go install github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen@v2.6.0
oapi-codegen -config oapi-codegen.yaml api/openapi/spec.yaml
```

约定：

- 不手动修改 `internal/api/generated/` 下的生成文件
- 业务实现在 `internal/api/handler/`，实现 `ServerInterface`
- 变更生成接口先改 `spec.yaml`，再生成，最后补齐 handler；手写路由变更同步上面清单

### 持续集成

NAS 是主要部署场景，交叉编译无法确认程序能否在目标机器及其容器中运行。
`.github/workflows/build.yml` 在主分支推送、面向主分支的 PR、手动运行和 `v*` 标签上执行以下检查。

| 运行环境 | 检查范围 |
| --- | --- |
| Linux x64 和 ARM64 | 在各自原生运行器上编译、执行 `go vet`、全包测试和 PostgreSQL 16 隔离测试。拉取 Compose 镜像，核对实际架构并执行 `nginx -t`。 |
| Linux ARM64 | `verify-arm64` 和 `test-postgres-arm64` 使用发布参数 `CGO_ENABLED=0`。上传前确认 ELF 为 AArch64，在 Compose 指定的 Alpine 镜像里运行本次构建的 core，检查帮助中有 `-config`。 |
| Linux x64 | 另跑 `gofmt`、ARMv7 编译、OpenAPI 生成漂移检查、配套服务版本检查、环境变量键集比对和三种 Linux 架构的镜像清单校验。用 Node 22.15.0 测试并构建前端，只上传一份 `ui-dist`。 |

两个架构都会检查 `CORE_BIND`、`UI_BIND`、`.env.example` 与 Compose 覆盖示例。
五种 core 产物保留原文件名。打 `v*` 标签时还会构建配套服务，Linux ARM64 版本同样原生编译。
所有验证和构建通过后，Release 直接使用验证阶段生成的前端包。

---

## 致谢

这个项目的每一行代码，都站在 [Paily Connect](https://github.com/openpaily) 团队的肩膀上。

2026 年，他们因为资源与精力有限，决定停止运营并开源全部核心代码。在那封告别信里，
他们写了这样一段话：

> 我们始终相信，开源不仅意味着分享代码，也意味着让一个项目拥有超越原本团队的可能。
> 今天，我们也成为了其中的一分子。
>
> ……
>
> 我们希望通过开源，让 Paily Connect 过去积累的一些代码和思路能够继续被看到、被研究，
> 也希望如果有人对这个项目感兴趣，可以在此基础上继续构建自己的服务。
>
> ……
>
> 保持前行，保持热爱。

这份 README 里提到的每一个「修正」和「新增」，本质上都是在他们打好的地基上继续盖房子。
内联依赖、补 `Latency` 字段、修构建与依赖——如果不是他们先把架构搭清楚、把代码整理干净
并选择开源，这个分支根本不会存在。

感谢每一位使用过、反馈过问题、提供过建议，以及曾经关注过 Paily Connect 的人。

也感谢你读到这里。如果这个项目对你有一点用，那就够了。

**保持前行，保持热爱。**

---

## 许可

[AGPL-3.0](LICENSE)

