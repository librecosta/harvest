# Harvest V2-B 验收记录

基线为 `develop` 上的 `f865061`。本文件随 V2-B 实现提交，当前数据库迁移版本为 10。验证日期为 2026-12-02（中国标准时间），使用 Windows amd64 原生 Go 1.27.4 和 PostgreSQL 18.6。

## 原生集成与容量

- `task check` 验证格式、依赖、静态检查、测试、原生构建和 SQL 生成一致性。
- `task check:native` 在隔离 PostgreSQL 覆盖完整清单同步、失败保留、成员去重、撤销、分页和过期 Cursor 恢复。两个区域的模拟消费端独立取得各自匹配的结果。Steam Catalog 夹具验证两页续跑、重放和独立目录，Steam Events 夹具验证正文与互动各自更新，部分成功夹具验证 Work 和 Run 的统计。
- `task check:native:workers` 使用实际 Center 和两个独立原生 Worker 进程完成工作。受控回执丢失、租约撤销和截止、部分结果及持久化 `Retry-After` 另有回归验证。
- `task check:native:budget` 使用两个出口组共用的单次日额度。第一个出口用完后，第二个出口拿不到授权，Work 保持 `pending`，尝试次数为 0。Capacity API 显示需求 1、容量 0、缺口 1，限制因素为 `daily_budget`。提高日额度后，同一 Work 可领取。错过的 24 个 Players 小时槽只生成当前槽。
- 模拟 30 次/分钟、并发 1、实测延迟输入 5 秒时，31 项约需 155 秒。1,000 项在一小时内的估算上限为 720 项，缺口 280。共享账户、物理出口、固定窗口重置和接近截止时间分别参与容量估算。对于允许重试的可用策略，每 10 次预测需求预留 1 次重试。

## 实际开发库和运行

停用旧 Worker、Center 及 GoFurry 进程内的旧 Consumer，保留一份已用 `pg_restore --list` 检查的开发库归档。确认数据库及角色均为 `harvest_dev`、旧迁移版本为 15。按 Schema 范围清除 `harvest` 和 `public.goose_db_version`，在原连接上创建 `harvest_v2` 并应用 1–10。GoFurry API 使用本机副本配置恢复，未启用旧采集 Consumer。

实际 Center 监听 18080，两组 Worker 分别监听 18083 和 18084。现有直连和 SOCKS5 路径经公网回显检查拥有不同出口，两者都从 Center 领取并有实际请求结算。产品来源清单由临时回环夹具提供，采集请求由运行在 Windows 的 Worker 发往真实 Steam 和公开站点。

| 采集项 | 真实样本 |
| --- | --- |
| Steam AppDetails v3 | AppID 440，详情、丰富详情、价格和媒体均入库。 |
| Steam StoreBrowse、Events、Players、News | AppID 440 有 10 个素材槽，含标准 `library_capsule` 及 `library_capsule_2x`。入库 4 则公告各自的正文与互动、UTC 整点 Players 样本及备用 News。 |
| Web HTTP、DNS、TLS | 公开站点的 HTTP、HTML、DNS 和 TLS 均入库。首轮两个 TLS Work 复用同出口的 HTTPS TLS 事实，无额外探测请求。 |
| Web 扩展 | RFC Editor Sitemap 入库。直连 RDAP 超时后，使用已有 SOCKS5 路径取得两个域名的 RDAP 结果。Robots 和 Assets 获得可用内容。最后一轮仍出现来源路径缺失、解析器或传输错误，旧成功结果继续可用。 |
| Steam Catalog | 模拟 Steam 分页响应通过采集、提交及 PostgreSQL 验收。本机现有配置缺少 Steam Catalog API Key，未进行该端点的真实外网采集。 |

两组出口总共结算 45 笔网络授权，实际发出 95 次请求，归还 323 次未用额度。单个配置窗口中最多 16 次 DNS 请求，HTTP 最多 9 次。首轮 DNS 16 次请求在 36.91 秒内完成，约 26 次/分钟。按请求类别计，单次真实请求平均约 46–3,028 毫秒，授权到结算的平均时间约 4.09–16.25 秒，包含本地限流等待。预热一次后，各测 10 次回环就绪请求，均值为 Center 19.29 毫秒，两个 Worker 分别为 0.22 和 0.23 毫秒。Center 数值包含实际 PostgreSQL 检查。

收尾前数据库有 51 条当前结果、69 条缓冲记录和 58 条去重内容。内容 JSON 占 35,530 字节，内容表含索引占 147,456 字节。重复 AppDetails 没有追加相同详情或媒体正文，同价观测产生一条轻量确认。同一 UTC 整点的再次运行仍只有一条 Players 样本。

实际测量范围为本机 Windows、现有开发库和少量真实来源。双区域吞吐和真实产品的持续小时消费归入 V2-C。验收用清单、凭据和计划在采样后撤下，Center 与两个 Worker 继续运行。

## 启动

```powershell
task build
./bin/harvest.exe migrate status --config ./config.yaml
./bin/harvest.exe migrate up --config ./config.yaml
./bin/harvest.exe serve --config ./config.yaml
./bin/harvest.exe worker --config ./config.worker.yaml
```

Center 与每个 Worker 各自在独立终端运行。其他 Worker 使用各自的私有 YAML、稳定 Worker 名称和独立就绪端口。用 `/livez` 和 `/readyz` 检查各进程。按实际物理出口分组，配置对应请求类别，并让跨出口共用上游额度的策略引用同一账户。

## V2-C 接口

- 产品提供凭据保护的完整库存端点。Steam 返回 `{"app_ids":["440"]}`，Web 返回 `{"urls":["https://example.com"]}`。Center 通过 `POST /internal/v2/management/product-sources` 登记，运行准备和显式 `POST /internal/v2/management/product-sources/sync/{provider}` 都可触发完整同步。
- 产品按 `<product_key>/<region>` 凭据访问 `GET /internal/v2/results/{provider}/snapshot`，读完 `next_page` 后保存 `cursor`，并随本地结果原子推进。后续读 `GET /internal/v2/results/{provider}?after=<cursor>`。HTTP 410 要求重新做快照。每页最多 50 条。
- Steam Store Events 的 `event_article` 和 `event_interactions` 使用相同的 `source_key` AppID 和 JSON `condition_key`，其中 `announcement_gid` 和 `language` 都以字符串表示。互动次数变更只产生互动结果。价格确认可不含正文，Players 的 `sample` 用真实小时槽和观测时间区分。
- Admin 使用 `/internal/v2/management` 下的 `/product-sources`、`/plans`、`/runs/{id}`、`/runs/{id}/capacity`、`/network` 和 `/result-retention`。配置更新携带当前 revision。Run 的 `partial_count` 统计仍有未满足分项的 Work，容量中的时长以纳秒为单位。
