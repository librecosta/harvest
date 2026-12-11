# Harvest 生产部署

Center 部署在 CN Linux 主机，使用本机 PostgreSQL。CN 与 INTL Worker 独立部署，各自使用真实网络出口并经私有 HTTPS 访问 Center。运维与注册通过 Admin 或 Center 的私有管理 API。原生工作流程见 [开发指南](harvest-v2-development.md)。

## 构建、配置与数据库

生产 Linux amd64 主机使用 GHCR 产物，只需要 Docker Engine 与 Compose。构建由 GitHub-hosted runner 完成。选择与镜像对应的正式部署配置，可用 Git 获取：

```sh
git fetch origin master
release='替换为正式完整提交SHA'
git merge-base --is-ancestor "$release" origin/master
git switch --detach "$release"
```

在仓库外创建 `/srv/apps/harvest/images.env`，将占位值换为发布记录中的 SHA 或完整 Digest。Center 和 Worker 共用该镜像及发布 SHA。各主机独立选择已确认兼容的正式版本。生产固定版本，`latest` 只用于识别最新发布。

```sh
HARVEST_IMAGE='ghcr.io/librecosta/harvest:sha-<已验收的完整提交SHA>'
```

在同一维护终端加载镜像配置，再执行下文命令：

```sh
set -a
. /srv/apps/harvest/images.env
set +a
```

备用源码构建在构建机执行。按工具链和本机架构准备相应镜像：

```sh
# 备用源码构建；Center 与 Worker 使用同一个打包产物
task build:linux
docker build -t harvest:local .
export HARVEST_IMAGE=harvest:local
```

从 [Center](../deploy/center.example.yaml)、[Worker](../deploy/worker.example.yaml) 和 [迁移](../deploy/migrate.example.yaml) 模板生成 `/srv/apps/harvest/` 外部 YAML。替换占位值，保护私有文件并让容器 UID 65532 可读。
Center 通过 `librecosta-backend` 私网连接本机 PostgreSQL 并提供 Admin 所用别名 `harvest`。GoFurry 和 Worker 使用私有 HTTPS DNS 名与有效证书，遵循 [入口示例](../deploy/nginx.example.conf)。Center 的 `/internal/v2/management/` 仅用于本机私网 Admin 和授权维护者。Worker 的健康端口只在容器内回环监听。跨主机使用可信证书，私有 CA 可只读挂载合并后的系统 CA bundle 到 `/etc/ssl/certs/ca-certificates.crt`。另外允许 Worker 按已批准的网络策略访问各采集来源。

在全新 CN 主机上可用 `docker network create --internal librecosta-backend` 建立 Center、Admin 和本机 PostgreSQL 使用的私网。使用宿主原生 PostgreSQL 时，在 YAML 中填容器可达的私网地址并限定 5432 的访问来源。

在 CN PostgreSQL 18 以管理员执行一次建库和设置独立密码。以下 `psql` 使用已选定的维护连接。

```sh
psql -X -d postgres -f deploy/database/provision.sql
psql -X -d postgres -c '\password harvest_migrator'
psql -X -d postgres -c '\password harvest_runtime'
migrate_harvest() {
  docker run --rm --network librecosta-backend \
    --mount type=bind,src=/srv/apps/harvest/migrate.yaml,dst=/run/migrate.yaml,readonly \
    "$HARVEST_IMAGE" migrate "$1" --config /run/migrate.yaml
}
migrate_harvest status
migrate_harvest up
psql -X -U harvest_migrator -d harvest -f deploy/database/grants.sql
migrate_harvest status
```

Migrator 拥有库和 `harvest_v2`，运行账号只写业务 schema，读取 `public.harvest_goose` 用于就绪检查。维护工具执行嵌入的 SQL 与 Go 迁移，空库无需装载旧表。

## 启动与首次接入

在 CN 启动 Center。在每台 Worker 宿主设置独立项目、YAML、状态目录和经认证的稳定名称。状态目录需要 UID 65532 可写，`state_file` 保存冷却状态。每个 Name 匹配独立的 Center Worker 凭据。每个出口填写实际地理位置与 `egress.profiles`，即使同台机器也通过 Center 认证的协议接入。

```sh
export HARVEST_CONFIG=/srv/apps/harvest/center.yaml
center() { docker compose -f deploy/compose.yaml "$@"; }
center config --quiet
center up -d --no-build --wait
center ps
center logs --tail 100 -f harvest

# 在每台 Worker 机器设置相应配置目录和项目名
export HARVEST_WORKER_CONFIG=/srv/apps/harvest/worker.yaml
export HARVEST_WORKER_STATE=/srv/apps/harvest/worker-state
install -d -o 65532 -g 65532 -m 0700 "$HARVEST_WORKER_STATE"
worker() { docker compose -p harvest-worker -f deploy/worker.compose.yaml "$@"; }
worker config --quiet
worker up -d --no-build --wait
worker ps
worker logs --tail 100 -f worker
```

在 Admin 的 Harvest 网络工作区新增或核对 Worker、节点、出口组、实际限额策略与来源账号。确认认证心跳及可领用节点，再依据实际需要建计划并在 Run 中核验。多条路径共享上游限制时使用同一出口组。用独立的 `auth.products` GoFurry 令牌服务产品请求与结果接口，分别注册 `gofurry/steam` 和 `gofurry/web`。Registry 的 Endpoint 填 GoFurry 私有 HTTPS Origin 加 `/internal/v2/harvest/sources/steam` 或 `/internal/v2/harvest/sources/web`，Credential Ref 使用 Center 配置的 `gofurry-inventory`。同步各 Provider 后在 Admin 核查覆盖、成员版本与 Run。空源清单可用，游戏和网站成员由 GoFurry 正常业务录入形成。 [Admin Harvest 工作区](https://github.com/librecosta/admin/blob/develop/docs/harvest-management.md) · [数据库契约](../contracts/database.md)

## 更新、恢复和备份

`worker stop` 与 `center stop` 分别停止本地项目。各自的镜像版本通过宿主机的外部配置维护。若有新迁移，先停 Center 写入并暂停 Worker，检查备份，迁移和重新授权后先启动 Center，再恢复 Worker。以 Center `/readyz` 和 Worker 认证心跳确认恢复。Worker 可从已保存冷却状态恢复，Center 保持带围栏的租约和回执。

备份 Center PostgreSQL、私有 YAML 与入口 TLS 配置，以及各 Worker 的本地冷却文件。保留产品源注册 UUID、成员版本和现行结果位置。当恢复后的数据库落后于已经交付的结果位置，产品需从新快照恢复游标并记录缺口。Center 返回 410 的常规恢复同样使用现有快照协议。

## 更新顺序与回退

1. 取得选定的 master 提交与对应镜像版本。比较新旧提交的 Compose、YAML 示例及迁移目录。更新外部镜像与私有配置，保留上一版 SHA 和配置。
2. 在 Compose 项目执行 `center config --quiet` 和 `center pull`。每台 Worker 也执行 `worker config --quiet` 和 `worker pull`。用选定镜像执行上文 `migrate_harvest status`。
3. 有待应用迁移时验证备份可恢复，停止受影响的写入，按上文执行 `migrate up`、Runtime 授权及 `migrate status`。
4. 运行 `center up -d --no-build --wait`，再在各宿主运行 `worker up -d --no-build --wait`，检查就绪、`ps`、日志和关联服务。生产只更新指定镜像。
5. 若数据库结构和持久状态仍兼容，可把镜像与配置切回先前 SHA 或 Digest。数据库恢复是独立操作，需停止写入并按已验证的备份恢复数据库及关联状态。检查介于备份点与恢复之间的写入、媒体和采集游标。

## 发布分支

`develop` 提供日常快速检查。将验证通过的提交推进到 `pre-master`，候选检查通过后再推进到 `master`。正式构建要求 master 与通过验证的候选代码树一致。正式镜像用完整 SHA 标识。若维护者为选定提交提供正式版本标签，发布同时生成该标签。
