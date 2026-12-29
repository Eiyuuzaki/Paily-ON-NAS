# 构建与部署

## 手动构建

需要 **Go 1.26+**。

```bash
go build -o paily-core ./cmd/server
```

交叉编译（NAS / ARM）：

```bash
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 \
  go build -trimpath -ldflags="-s -w" -o paily-core-arm64 ./cmd/server
```

已验证 `go build ./...` 与 `go vet ./...` 均无错误。由于依赖已内联，
**构建不再需要访问 `openpaily/paily-fetch`**，只需能拉取通用第三方库
（gin、gorm 等）。

### 关于镜像

本仓库**不再提供 Dockerfile**。线上部署方式一直是「compose 用 `alpine` 基础镜像 +
挂载 `./bin/` 里的预编译二进制」，Dockerfile 从未参与实际部署，却随 Release 一起分发，
只会腐化（最后一次修改停在 10 月，与当前 compose 的挂载方式已经脱节）。

需要镜像时可在本仓库外自行编写，把编译产物放进一个 `alpine`/`scratch` 镜像即可；
如果长期需要，建议新增一条独立的镜像构建与发布链路，而不是把 Dockerfile 留在这里当装饰。

### 不用 Docker 直接跑

```bash
cp config.example.yaml config.yaml
# 编辑 config.yaml：数据库 DSN、管理员密码、服务密钥、JWT 密钥、checkers
./paily-core -config ./config.yaml
```

> **生产以 PostgreSQL 为准**
>
> `database.type` 只接受 `postgres` / `sqlite`（默认 `postgres`）；其他值（含拼错的
> `postgresql`、`pg`、空串）在启动时直接报
> `unsupported database.type "...": use "postgres" or "sqlite"`。
>
> sqlite 驱动自 PR #3 起改为纯 Go 的 `glebarez/modernc` 实现，`CGO_ENABLED=0` 的发布
> 二进制也能直接打开 SQLite——本地开发/单机试用可用，但生产仍建议 PostgreSQL。
> `database.dsn` 为空会拒绝启动。
>
> 建议数据库放在 NVMe、至少 2 核 4G 的机器上。

---

## 升级前验证

新旧版本的急测领取协议不同。备份数据库、暂停旧 Checker，先更新 Core 再启动匹配版本的 Checker。打包发布前确保 `.github/companions.lock` 的 `CHECK_REF` 指向已发布的配套提交，不能只重编 Core。队列迁移与回退限制见 [配置与 API](configuration-and-api.md)。

将 PostgreSQL 16 的 `initdb`、`pg_ctl` 加入 PATH，以非管理员用户运行 `CHECKER_TEST_POSTGRES=1 go test -count=1 -run '^TestPostgresDelivery$' ./internal/checker`。该测试新建临时集群，不使用外部数据库连接串。

## 完整目录结构

```text
paily-on-nas/
├── docker-compose.yml           # 五服务编排（含 ui profile）
├── .env.example                 # 环境变量模板 → 复制为 .env
├── etc/
│   ├── core.yaml.example        # 主服务配置 → 复制为 core.yaml
│   └── check.yaml.example       # 测活配置   → 复制为 check.yaml
├── bin/                         # 三个配套服务二进制均须从 Release 下载
│   ├── paily-core
│   ├── paily-fetch
│   └── paily-check
├── scripts/                     # 解锁检测脚本（可选）
├── ui/                          # 管理界面源码
│   ├── dist/                    # 构建产物（npm run build 生成，不入库）
│   └── nginx.conf               # 管理界面反代配置
├── data/postgres/               # 数据库存储 PGDATA（自动创建，只挂给 postgres）
└── data/core/                   # core 自己的数据目录（如 ipscan 候选文件）
```

---

> **升级迁移**：core 不再挂载整个 `./data`（含 PGDATA），只挂 `./data/core`；
> 旧的 `./data/cfst-candidates.txt` 移到 `./data/core/cfst-candidates.txt`。
> `.env` 必须新增 `PAILY_AUTH_SUBSCRIBE_TOKEN`，见 README 快速开始。
>
> **日志轮转与存量日志**：compose 的 `x-logging`（json-file，10m × 3）只对
> 重建后的容器生效。`docker compose up -d` 因配置变化重建容器时，旧的无界
> 日志随旧容器一并删除；但存量部署若日志已涨满磁盘，重建本身可能先因磁盘
> 满失败（postgres 写失败、整栈停摆）。升级前先截断旧日志再 `up -d`——用
> `truncate` 原地清零，不要 `rm`（docker 仍持有该文件，删了空间不释放、
> 后续日志也无处写）：
>
> ```bash
> for c in paily-postgres paily-core paily-fetch paily-check paily-ui; do
>   p=$(docker inspect -f '{{.LogPath}}' "$c" 2>/dev/null) || continue
>   [ -n "$p" ] && sudo truncate -s 0 "$p"
> done
> df -h   # 确认空间已释放，再 docker compose up -d
> ```

## 各架构的启动方式

请选择与 NAS 系统架构对应的 Release 包。64 位 ARM 系统（`uname -m` 显示 `aarch64`）选 `paily-on-nas-arm64-bundle.tar.gz`，
因为 Compose 会把包里的 `bin/` 挂进容器，拉取匹配的基础镜像不会改变这三个程序的指令集。

```bash
# 四个基础服务（core / fetch / check / postgres）
docker compose up -d

# 再加上 Web 管理界面（compose 里唯一的 profile 就是 ui）
docker compose --profile ui up -d
```

> `--profile ui` 只控制是否启用管理界面。ARM64 和 x64 共用上面的启动命令，无需指定架构 profile。

---

## 关键配置速查

| 配置项 | 环境变量 | 说明 |
| --- | --- | --- |
| `database.type` | `PAILY_DATABASE_TYPE` | `postgres`（默认）或 `sqlite`（纯 Go 驱动，`CGO_ENABLED=0` 也可用；生产推荐 `postgres`） |
| `database.dsn` | `PAILY_DATABASE_DSN` | PostgreSQL 连接串 |
| `auth.admin_password` | `PAILY_AUTH_ADMIN_PASSWORD` | 管理端登录密码 |
| `auth.service_secret` | `PAILY_AUTH_SERVICE_SECRET` | fetch / check 上报用的共享密钥 |
| `auth.jwt_secret` | `PAILY_AUTH_JWT_SECRET` | JWT 签名密钥（≥32 字符） |
| `checkers[].secret` | `PAILY_CHECKERS`（JSON 数组，整体覆盖列表） | 每个测活后端的独立密钥；compose 部署仍手工写两份 YAML，不走环境变量 |

环境变量优先级高于配置文件，前缀 `PAILY_`，嵌套键的 `.` 替换为 `_`。

仓库默认值与当前 NAS 生产覆盖值并不相同，排查时不要混用：

| 项目 | 仓库默认值 | 当前 NAS 实际值 |
| --- | --- | --- |
| 监听端口 | `21380`（代码内置默认） | `21380` |
| 数据库 | `postgres`（代码内置默认） | `postgres` |
| 测活周期 | `CHECK_CRON=0 0 */2 * * *`（每 2 小时） | `0 0 */6 * * *`（每 6 小时，由 NAS `.env` 覆盖） |
| 单轮测活超时 | `CHECK_CYCLE_TIMEOUT_MINUTES=300`（compose 与 `.env.example` 默认） | `300`（由 NAS `.env` 覆盖） |

`fetch` / `check` 的周期与超时属于伴生服务配置；仓库 compose 只提供默认值，
生产 NAS 通过 `.env` 显式覆盖。后续核对线上状态时，以 NAS `.env` 和容器实际环境为准。

完整的启动配置与运行时配置列表见
[configuration-and-api.md](configuration-and-api.md)。

---

## 部署踩坑记录

按真实部署（ARM NAS + Docker）遇到问题的顺序整理。

### 1. 容器网络分裂

改了 `docker-compose.yml` 里的 `name:` 字段后，新旧容器会落在不同网络，
表现为 `lookup core: no such host`。

```bash
docker compose down
docker rm -f $(docker ps -aq --filter name=paily-) 2>/dev/null
docker network ls | grep paily   # 删除残留网络
docker compose up -d
```

### 2. 容器自定义 DNS 与服务名解析

`dns:` 会绕过 Docker 内嵌 DNS（`127.0.0.11`），配错后会出现
`lookup core: NXDOMAIN`。现行 compose 只在 `fetch` 服务上显式配置公共 DNS，
用于绕过容器内嵌 DNS 对部分订阅域名的解析超时；不要把它照搬到 `core`、
`check` 或 `postgres`，也不要在未验证的情况下删除它。

### 3. 替换二进制报 `Text file busy`

容器正在运行该二进制时无法覆盖。

```bash
docker compose stop core
cp new-binary /path/to/bin/paily-core
docker compose up -d core
```

### 4. 大文件上传到 NAS

SFTP 常规 `UploadFile` 在 28~36 MB 的二进制上会报 "Failure"。可行做法是
分块写入：`Create()` 打开流 → 512 KB~1 MB 分块写入 → 先写临时文件
`/tmp/xxx.tmp` → 手动 `mv` 到目标位置。

### 5. v1.5.6 部署验收

部署后必须同时确认 core 和 UI 返回 HTTP 200，等待 cache rebuild 完成，并用订阅 token 验证订阅返回 HTTP 200 且包含代理条目。配置并发保护可用有效 AdminJWT 获取 `/api/v1/config` 的 ETag，再使用过期 `If-Match` 发送空 PUT，预期返回 409；该请求不会修改配置。

checker 日志应先出现 `checker: processing done`，再出现 `cache: rebuild complete`。若顺序相反，说明订阅可能暂时使用上一轮评分。

### 6. 管理界面容器

nginx 配置做了同源反代（`/api/` → core，`/clash`、`/singbox`、`/base64` 同步代理）。
界面里的订阅链接按部署形态推导：`CORE_BIND` 为回环/`localhost` 时走 UI 同源
反代（链接即面板的协议/主机/端口）；填具体 LAN IP 时直连链接携带该 IP 与
`CORE_PORT`；未设/全网卡时用打开面板的主机名加 `CORE_PORT`（默认 21380）。
`PAILY_SERVER_LAN_VIA_UI` 可强制选择。收紧暴露面时 `CORE_BIND` 与 `UI_BIND`
要一起设——ui 反代的是同一套管理/订阅面。复制在 http 内网也可用
（Clipboard API 不可用时退回 execCommand）。

前端构建产物放 `ui/dist/`（`cd ui && npm ci && npm run build` 生成，不入库），
用 `docker compose --profile ui up -d` 启动。

### 7. 网络排查：网段冲突 / 宿主 IPv6 受限

compose 固定网段 `172.20.0.0/16` + `fd00:beef:10::/64` 并强制
`enable_ipv6: true`。与宿主既有网段冲突、或宿主 Docker 的 IPv6
受限时整栈起不来（`docker compose up` 在建网络阶段报错）。

换网段须三处同步（compose 文件注释亦有）：① `networks.paily` 的两个
subnet；② ui 服务的静态 `ipv4_address`/`ipv6_address`（须落在新网段）；
③ core 的 `PAILY_SERVER_TRUSTED_PROXIES`（`.env` 覆盖或 compose 默认值，
须与 ui 新静态 IP 一致），否则登录节流按 ui 容器 IP 合并计数。

宿主完全不能开 IPv6 时，用 override 关掉（`docker-compose.override.yml`，
与测 WARP 的 override 是同一文件，按需合并两段）：

```yaml
services:
  ui:
    networks:
      paily:
        ipv6_address: !reset null
networks:
  paily:
    enable_ipv6: false
    ipam:
      config: !override
        - subnet: 172.20.0.0/16
```

关 IPv6 后 v6 入口那套（entryip 的 v6 colo、v6 节点分发）不可用；
`PAILY_SERVER_TRUSTED_PROXIES` 里的 v6 条目留着无害，ui 的 v4 静态
地址仍被信任。改完先 `docker compose --profile ui config` 校验渲染，
再 `docker compose down` 后重新 `up -d`（旧网络需先删）。

### 8. 宿主文件权限（cap_drop 之后）

五服务都 `cap_drop: [ALL]` 只按需 `cap_add`。core/check 以 root 跑并补了
`DAC_OVERRIDE`（core 另有 `FOWNER`），所以宿主属主非 root、权限
0600/0700 的 `tokens/`、`data/core/`、`etc/*.yaml`、`scripts/`、`bin/`
仍可读写执行；若自行改 compose 去掉这两个 cap，上述文件必须改成容器
root 可读（或把属主改成 root），否则 core 起不来或 token 写不进去。

fetch 以 `nobody`（65534）跑且无任何 cap：宿主 `./bin/paily-fetch`
必须对 other 可读可执行、`bin/` 目录对 other 可穿越，建议
`chmod 755 bin bin/paily-fetch`。二进制是 700/750 时 fetch 会
`permission denied` 反复重启；compose 无法代改宿主权限，换二进制后
请复查。校验：`docker compose ps` 中 fetch 为 healthy，且
`docker compose exec fetch ls -l /app/paily-fetch` 能列出文件。

### 9. 已知限制（文档注明，不修）

- **订阅限速按 IP 计数**：同一 NAT 出口后的多个客户端共享失败额度；
  正确 token 始终放行并清零，所以正常客户端不会被邻居的失败锁死，
  但错误 token 的客户端在额度耗尽后要等窗口结束才恢复 401（期间
  429）。这是有意取舍：按 token 计数无法区分猜测者与持错 token 者。
- **空池宽限期**：全新安装、节点池从未非空时，订阅先返回 503
  （`subscription pool is empty; waiting for first nodes`，带
  `Retry-After`），首次成功重建满 2 小时且至少两次重建后仍为空才
  放行空订阅 200。冷启动时节点因停机过期也不会把客户端最后一份
  可用订阅覆盖成空。急需立刻验证链路时先加一个可用源等节点入池，
  不要靠改宽限期绕过。
- 部分 NAS 挂载不支持 SQLite 的 WAL 辅助文件。程序自动启用 WAL 后若打开数据库失败，
  会记录警告，保留 `busy_timeout` 并去掉自动添加的 WAL 设置重试一次。
  若重试仍失败，启动会停止。DSN 中明确指定的 `journal_mode` 始终保留。
  回退无法解决目录只读或数据库损坏等问题，生产部署仍建议使用 PostgreSQL。
