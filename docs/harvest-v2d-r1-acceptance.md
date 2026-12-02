# Harvest V2-D-R1 目标感知出口与传输验收

## 路由契约

Worker 私有 YAML 上报路径的实际地区，Management API 的网络节点配置保存 `region` 与 `egress_set`。例如实际位于 JP 的节点只有在节点配置明确将其加入 `INTL` 时，才可以执行 Steam。多个路径共用一个实际公网出口时使用相同的 `egress_group`。产品地区、Steam 商店市场、请求语言、实际出口地区和出口集合是独立字段。

所有 Steam Collection Kind 使用 `egress_set: INTL`，包括 Catalog 和备用 News。商店条件继续来自各采集项的 Market 和 Language。Web 空 Scope 表示 Auto。固定地区使用 `egress_region`，固定出口集合使用 `egress_set`，多地区观测分别配置多个 Scope。HTTP 周期计划保留固定地区观测，并为内容获取配置 Auto。两个 Scope 在相同采集窗口内可共享符合条件的成功 HTTP 响应。HTTP 采集取得的有效 TLS 证据按实际出口组和地区复用。

Center 用来源、采集项、解析器与公网出口组维护最近有效访问、连续网络失败、近期延迟和临时不可用状态。正常采集更新状态，14 天未更新的记录分批清理。新来源可以使用符合规则的健康节点，近期访问成功的出口优先，其他健康出口随等待时间参与调度。固定地区的失败保留其原地区记录。

网络故障可在原 Work 下重派。第一次授予授权时固定尝试上限，授权账本仍按每次实际 HTTP 等请求计量。网络故障先持久化成功的独立采集结果，再结算额度及等待重派。等待额度或节点可用性不消耗请求尝试。认证/策略拒绝、Robots 明确禁止、资源不存在、限流及解析错误按各自语义处理。单次请求沿用数据库 `timeout_seconds`，DNS、TCP、代理握手、TLS、写请求、响应头及正文受同一 Deadline 和 Work 授权窗口约束。健康检查仍有自己的短超时。

运行诊断提供实际 Worker、出口组、地区、集合、失败阶段、阶段相关错误、平均耗时、重排及实际换路。即时请求条目提供 `worker`、`egress_group`、`actual_region`、`actual_set`、`failure_stage` 与 `redispatched`。容量估计按外部条件与来源状态排除已知暂时不可达的组，按物理组、Worker 和共享账户计入可用额度。路由经验不足时显示估算不确定性。

## 受控 Windows 验收

- 原生 PostgreSQL 验证 CN/INTL 节点条件、未知来源、最近可达偏好、固定 CN 观测和缺少国际出口。同一 Work 在另一个 Worker 上恢复成功，另有两次失败后按尝试上限终止的用例。旧授权提交重放仍只结算一次。双地区 HTTP Run 保留两地观测，Auto 复用了成功响应。相同的 Players 小时槽和全域/即时共享流程通过原生测试。
- 原生 Center、两 Worker 进程、Catalog 和共享日额度检查通过。源可达性测试中的 US 标签只用于隔离环境。
- 注入 2.15 秒 TCP 连接延迟后，4 秒请求预算成功取得响应。80 毫秒预算返回连接阶段超时。HTTP 代理明确拒绝作为策略拒绝处理。
- GoFurry 在独立 CN 与 INTL PostgreSQL 中消费相同的 JP 证据。详情、Rich Details、媒体和版本、公告和互动、价格确认、事实和玩家样本按产品本地游标写入，保留实际市场、语言和出口。此结果属于受控测试。

## 开发环境复测

2026-12-02（Asia/Shanghai），Harvest `harvest_dev` 前向迁移至 **12**，GoFurry `gofurry_cn_dev` 前向迁移至 **202612030010**，Admin 开发库结构版本为 **202611050002**。迁移前分别备份并在隔离 PostgreSQL 中恢复了 Harvest 和 GoFurry。数据库保留现有业务数据与配额。

| 检查 | 实际结果 |
| --- | --- |
| Worker 01 | `dev-cn-worker-01`，`dev-cn-direct`，实际 CN，CN 集合 |
| Worker 02 | `dev-cn-worker-02`，`dev-cn-doh-proxy`，实际 CN，CN 集合 |
| `tool4furry.com` | Auto 由 Worker 01 在 CN 返回 HTTP 200 和英文标题，授权记录约 1.52 秒，消耗 1 次请求 |
| `example.org` | Auto 由 Worker 01 在 CN 返回 HTTP 200 和英文标题，授权记录约 1.11 秒，消耗 1 次请求 |
| Steam AppID 550 | US / English 和 CN / 简体中文都处于 `no_eligible_egress`，0 个授权、0 次请求 |
| Steam News | 实际常规计划为停用，备用 Provider 保留 |
| Admin | 使用真实 Harvest/GoFurry 服务，通过已有浏览器验收账号检查计划策略、两个真实节点、Run Worker/出口与缺少国际出口提示。新建表单保持精简状态标签 |

初次 R1 验收时，开发环境只有已确认可用的 CN 路径。协议、跨出口重派和两区域消费使用隔离环境验证。

## R1 补充修复

固定地区的 Web Work 遇到普通网络故障时，可在原地区重试。固定出口集合内可由其他符合条件的路径接手。重试沿用原 Work 的 `attempt_limit` 和执行窗口，按照实际请求结算额度。指定地区的结果仍由该地区观测产生。

出口成功记录和对应延迟参与排序 8 天，覆盖每周采集周期及一天的调度余量。优先出口同时满足健康、空闲槽位和预算条件时，最多享有 30 秒的调度优先期。优先出口繁忙时，其他可用出口可以立即领取。来源路由状态仍按原有 14 天的保留策略清理。

Windows 原生 `task check` 通过。隔离 PostgreSQL 通过全量初始化、从版本 12 升至 13 和 `TestNativeSourceRouting`，覆盖旧成功记录、优先等待边界、繁忙出口、固定 CN 的重试上限，以及固定 INTL 集合内 US 到 HK 的跨 Worker 恢复。真实 `harvest_dev` 备份后前向迁移至版本 13。

2026-12-02 晚间，在现有 Worker 02 上接入已通过 HTTPS 实测为香港出口的本机代理。节点 `dev-hk-mihomo` 的实际地区为 HK，显式加入 INTL。Steam Storefront 和 Web API 分别沿用每分钟 30 次的既有上限，节点并发为 1。Center 和两台 Worker 的就绪检查通过。如果本机代理切换了出口，需重新核实实际地区并同步节点配置。

Steam AppID 550 的实际预填请求（`01a2368a-22e0-735c-a724-37cf23bfb6e5`）复用了同一 Run 刚取得的两条结果。两次请求均由 Worker 02 经 `dev-hk-mihomo` 执行，2 个授权共实际使用 2 次。US/English 与 CN/简体中文请求均完成，取得《Left 4 Dead 2》的详情、Rich Details、媒体与对应市场的 USD、CNY 价格。真实出口复测限于 Steam；固定 Web 跨出口恢复使用隔离测试验证。

## Windows 开发启动

在对应仓库工作目录使用已配置的私有 YAML。

```powershell
# Harvest
harvest migrate status --config config.yaml
harvest serve --config config.yaml
harvest worker --config config.worker.yaml
harvest worker --config .local/v2-cutover-20261202/worker-02.v2.yaml

# GoFurry
go -C services/api run ./cmd/api --config ../../config.yaml

# Admin
task build
./bin/librecosta-admin.exe serve --config config.yaml
```

本机 Admin `17345`，GoFurry API `17321`、私有接口 `17324`，Harvest Center `18080`，Worker 就绪端口 `18083` 和 `18084`。
