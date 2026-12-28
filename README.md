# TiDB 分区表历史分区清理平台

Go 单体后端 + 内嵌前端（原生 JS SPA），直连 TiDB。分区删除与分区预创建完全拆分：删除读取保留策略配置，基于 TiDB 元数据解析分区边界生成 `DROP PARTITION` SQL，人工确认后执行，支持每日定时任务；预创建使用独立菜单页面，人工选择数据库 schema 与目标日期，自动发现 RANGE / RANGE COLUMNS 时间分区表并识别日/周/月/年粒度，按时间补齐缺失分区（不限制数量），人工确认后执行 `ADD / REORGANIZE PARTITION`。全链路提供执行日志与审计日志。

## 目录结构

```
cmd/server/main.go        程序入口（HTTP + 调度器 + 执行器）
internal/model            数据模型
internal/store            TiDB 控制面存储（配置/计划/日志/审计/调度/锁），内嵌 schema.sql
internal/tidbmeta         读取 information_schema 分区/列/表元数据
internal/planner          分区边界解析、过期计算、预创建规划、SQL 生成、快照哈希（含单测）
internal/service          删除预览/确认/取消/定时触发；预创建 schema 发现/预览/确认/取消
internal/scheduler        cron 调度 + 加载/重载
internal/api              HTTP API、登录会话、RBAC
web/                      前端静态资源（embed 进二进制）
migrations/schema.sql     控制面建表 SQL（与 internal/store/schema.sql 一致）
migrations/upgrade_v1.0.0_to_v1.1.0.sql  v1.0.0 控制面表手工升级脚本（普通 ADD COLUMN）
migrations/upgrade_v1.1.0_to_v1.2.0.sql  v1.2.0 拆分预创建的手工升级脚本
docs/precreate-partition-design.md        预创建与删除拆分设计文档
scripts/gen_demo_sql.js   生成演示分区表 SQL
scripts/demo_seed.sql     演示数据 SQL（db1~db4）
scripts/run_server.sh     本机启动脚本（ADDR 默认 :18080）
```

## 源码构建（Go 1.22+）

```bash
go test ./...
go build -trimpath -ldflags '-s -w' -o partition-platform ./cmd/server
# 交叉编译 Linux
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags '-s -w' -o partition-platform-linux-amd64 ./cmd/server
```

## 运行与访问

> 使用与配置说明（如何配置分区删除、分区预创建、生成/确认计划等）请参考 **`USER_MANUAL.md`**。
> 生产/客户环境部署请参考 **`DEPLOYMENT.md`**（TiDB 账号授权、系统表初始化、systemd 启动、验证与故障排查）。

- 控制面库表：`192.168.2.1:4704` 上的 `partition_admin` schema（与业务表同集群）。
- 启动（当前已通过 launchd 后台运行）：
  - 前台运行：`ADDR=:18080 ./bin/partition-platform`
  - 后台运行：`launchctl submit -l com.loop.tidb-partition-platform -- "$PWD/scripts/run_server.sh"`
  - 停止：`launchctl remove com.loop.tidb-partition-platform`
- 访问地址：`http://127.0.0.1:18080`
- 环境变量：
  - `TIDB_DSN`：默认 `root:root@tcp(192.168.2.1:4704)/?parseTime=true&loc=<APP_TIMEZONE URL 编码>&timeout=5s&readTimeout=60s&writeTimeout=60s`（默认 `APP_TIMEZONE=Asia/Shanghai` 时即 `loc=Asia%2FShanghai`）；自定义 `TIDB_DSN` 时需保证 `loc` 与 `APP_TIMEZONE` 一致
  - `ADDR`：默认 `:8080`（启动脚本里为 `:18080`）
  - `APP_NAME`：页面左上角与浏览器标题显示的项目名称，不配置时默认 `TiDB 分区管理平台`
  - `APP_TIMEZONE`：调度与分区边界计算使用的时区（IANA 名称），不配置时默认 `Asia/Shanghai`
  - `SESSION_SECRET`：不配置时启动随机生成（重启后需重新登录）
  - `PRECREATE_REQUIRE_SECOND_REVIEW`：预创建确认是否要求双人复核（默认 `false`；设为 `true`/`1`/`yes` 后确认人不能与计划生成人相同）

## 初始账号（存储在 `partition_admin.platform_user`，密码 bcrypt 哈希）

| 用户名 | 密码 | 角色 | 权限 |
| --- | --- | --- | --- |
| admin | admin123 | admin | 全部权限 |
| operator | operator123 | operator | 配置变更、生成/确认执行计划、修改定时任务 |
| viewer | viewer123 | viewer | 只读查看 |

修改密码：`TIDB_DSN='...' ./partition-platform reset-password <用户名> <新密码>`。

## 演示环境

- 控制面表：`platform_user`、`partition_retention_config`、`partition_drop_plan`、`partition_drop_item`、`partition_precreate_plan`、`partition_precreate_item`、`execution_log`、`audit_log`、`schedule_config`、`cluster_lock`。
- 演示配置（已写入配置表）：
  - `db1.t1` 日分区（RANGE COLUMNS(created_at)），保留 180 天
  - `db2.t2` 周分区（RANGE COLUMNS(created_at)），保留 30 天
  - `db3.t3` 月分区（RANGE COLUMNS(created_at)），保留 180 天
  - `db4.t4` 月分区（RANGE(ts) 整型 epoch 秒），保留 180 天
- 重新灌入演示数据（会重建 db1~db4）：`node scripts/gen_demo_sql.js && mysql -h 192.168.2.1 -P4704 -uroot -proot < scripts/demo_seed.sql`

## 核心规则

- 过期判定：分区上界（开区间）`<= now - retention_days` 才删除；`MAXVALUE` 永不删除；至少保留 1 个分区；只删除连续前缀的过期分区。
- 保留天数与分区粒度：日分区保留 180~181 天；周分区保留 30~37 天（约 5 个完整周）；月分区保留 180~210 天（约 7 个月）。
- 确认执行时重新读取元数据并对比 `snapshot_hash`，分区发生变化则计划置为 `expired` 要求重新生成。
- 清理计划支持逐表手动执行（`POST /api/plans/{id}/items/{itemId}/execute`）：生成计划后每张待执行表可单独点击「执行此表」，分时删除以减少集中 DROP PARTITION 对 GC 的影响；单表执行前重新校验该表元数据与 SQL/分区列表一致，元数据变化的表单独标记 `expired`；计划在所有待执行表处理完后自动汇总为最终状态。
- 执行前获取 TiDB 租约锁 `cluster_lock`，防止并发/多副本重复执行。
- 前端不提交任意 SQL，所有 DDL 由后端校验标识符后生成；前端仅提交计划 ID 确认。
- 预创建分区（独立功能）：不再使用保留策略配置，也无预创建配置表；独立「预创建分区」页面现场勾选数据库（默认全选集群内可选库，可取消）并输入目标日期，扫描所选库下全部 RANGE / RANGE COLUMNS 时间分区表（忽略 HASH / LIST），自动识别时间语义与日/周/月/年粒度，按时间跨度补齐缺失分区且不限制数量。无 MAXVALUE 用 `ADD PARTITION`；空 MAXVALUE 用 `REORGANIZE PARTITION`（TiDB v7.0+）；MAXVALUE 有数据/不支持则 `skipped`。生成待确认计划，人工确认时校验快照，与删除共用 `cluster_ddl` 锁；审计动作为 `precreate_*`，日志通过 `execution_log.plan_type='precreate'` 区分。详见 `docs/precreate-partition-design.md`。
- 定时模式：仅触发删除清理，不触发预创建；`dry_run`（只生成计划 + SQL 日志）、`approve`（待人工确认）、`auto`（自动执行）；时区通过 `APP_TIMEZONE` 配置（默认 `Asia/Shanghai`），默认 cron `0 2 * * *`。

## API 摘要

- 认证：`POST /api/login`、`POST /api/logout`、`GET /api/me`
- 配置：`GET/POST /api/configs`、`PUT/DELETE /api/configs/{id}`、`POST /api/configs/{id}/toggle`。`GET /api/configs` 不带参数时返回全部配置数组（兼容旧调用）；带 `page`、`page_size`（1~200，默认 20）、`schema`（精确匹配数据库）、`table`（表名不区分大小写子串匹配）任一参数时返回 `{items,total,page,page_size,schemas}`
- 清理计划：`POST /api/plans/preview`、`GET /api/plans`、`GET /api/plans/{id}`、`POST /api/plans/{id}/items/{itemId}/execute`、`POST /api/plans/{id}/confirm`、`POST /api/plans/{id}/cancel`、`GET /api/plans/{id}/logs`
- 预创建：`GET /api/precreate/schemas`、`GET /api/precreate/schemas/{schema}/tables`、`POST /api/precreate/plans/preview`、`GET /api/precreate/plans`、`GET /api/precreate/plans/{id}`、`POST /api/precreate/plans/{id}/confirm`、`POST /api/precreate/plans/{id}/cancel`、`GET /api/precreate/plans/{id}/logs`
- 日志：`GET /api/logs?plan_type=drop|precreate`、`GET /api/audits`
- 调度：`GET/PUT /api/schedule`、`POST /api/schedule/trigger`
- 其他：`GET /api/overview`、`GET /api/users`、`GET /api/meta/partitions?schema=&table=`、`GET /api/health`

## 验证

- 单元测试：`go test ./...`（planner 覆盖删除日/周/月、整型 epoch、MAXVALUE、单次上限、快照哈希；预创建覆盖日/周/月/年自动识别、按目标日期补齐、无数量上限、ADD/REORGANIZE、MAXVALUE 有数据跳过、TO_DAYS/epoch/YYYYMMDD 边界、命名规则、快照哈希）。
- 端到端验证建议：登录鉴权与 RBAC、清理与预创建分离、预创建 schema 默认全选与取消部分库、目标日期计划生成、确认执行与日志/审计、删除定时任务不再产生预建项。
