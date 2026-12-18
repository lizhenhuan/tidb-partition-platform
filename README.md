# TiDB 分区表历史分区清理平台

Go 单体后端 + 内嵌前端（原生 JS SPA），直连 TiDB，读取保留策略配置，基于 TiDB 元数据解析分区边界，生成 `ALTER TABLE ... DROP PARTITION` SQL，人工确认后执行，支持每日定时任务与完整 SQL 日志。

## 目录结构

```
cmd/server/main.go        程序入口（HTTP + 调度器 + 执行器）
internal/model            数据模型
internal/store            TiDB 控制面存储（配置/计划/日志/审计/调度/锁），内嵌 schema.sql
internal/tidbmeta         读取 information_schema 分区/列/表元数据
internal/planner          分区边界解析、过期计算、SQL 生成、快照哈希（含单测）
internal/service          预览、确认执行、取消、定时触发
internal/scheduler        cron 调度 + 加载/重载
internal/api              HTTP API、登录会话、RBAC
web/                      前端静态资源（embed 进二进制）
migrations/schema.sql     控制面建表 SQL（与 internal/store/schema.sql 一致）
migrations/upgrade_v1.0.0_to_v1.1.0.sql  v1.0.0 控制面表手工升级脚本（普通 ADD COLUMN）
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

## 初始账号（存储在 `partition_admin.platform_user`，密码 bcrypt 哈希）

| 用户名 | 密码 | 角色 | 权限 |
| --- | --- | --- | --- |
| admin | admin123 | admin | 全部权限 |
| operator | operator123 | operator | 配置变更、生成/确认执行计划、修改定时任务 |
| viewer | viewer123 | viewer | 只读查看 |

修改密码：`TIDB_DSN='...' ./partition-platform reset-password <用户名> <新密码>`。

## 演示环境

- 控制面表：`platform_user`、`partition_retention_config`、`partition_drop_plan`、`partition_drop_item`、`execution_log`、`audit_log`、`schedule_config`、`cluster_lock`。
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
- 执行前获取 TiDB 租约锁 `cluster_lock`，防止并发/多副本重复执行。
- 前端不提交任意 SQL，所有 DDL 由后端校验标识符后生成；前端仅提交计划 ID 确认。
- 预建未来分区（可选）：配置 `precreate_interval`（auto/day/week/month）与 `precreate_ahead`（提前 N 个粒度）后，计划中额外生成预建 SQL：无 MAXVALUE 时 `ADD PARTITION`；最后一个分区为空的 MAXVALUE 时 `REORGANIZE PARTITION pmax INTO (...)`（TiDB v7.0+）；MAXVALUE 已有数据则跳过并提示人工处理。新分区沿用已有命名规则与边界格式，详见 `DEPLOYMENT.md` 3.4。
- 定时模式：`dry_run`（只生成计划 + SQL 日志）、`approve`（待人工确认）、`auto`（自动执行）；时区通过 `APP_TIMEZONE` 配置（默认 `Asia/Shanghai`），默认 cron `0 2 * * *`。

## API 摘要

- 认证：`POST /api/login`、`POST /api/logout`、`GET /api/me`
- 配置：`GET/POST /api/configs`（字段含 `precreate_interval`、`precreate_ahead`）、`PUT/DELETE /api/configs/{id}`、`POST /api/configs/{id}/toggle`
- 计划：`POST /api/plans/preview`、`GET /api/plans`、`GET /api/plans/{id}`、`POST /api/plans/{id}/confirm`、`POST /api/plans/{id}/cancel`、`GET /api/plans/{id}/logs`
- 日志：`GET /api/logs`、`GET /api/audits`
- 调度：`GET/PUT /api/schedule`、`POST /api/schedule/trigger`
- 其他：`GET /api/overview`、`GET /api/users`、`GET /api/meta/partitions?schema=&table=`、`GET /api/health`

## 验证

- 单元测试：`go test ./...`（planner 覆盖日/周/月、整型 epoch、MAXVALUE、单次上限、非法分区类型、快照哈希；预建分区覆盖 ADD/REORGANIZE、MAXVALUE 有数据跳过、TO_DAYS/epoch/YYYYMMDD 边界、命名规则、单次上限）。
- 端到端已验证：登录鉴权与 RBAC、配置校验、预览生成 SQL、确认执行 4 张演示表成功并记录 SQL 日志、二次预览无过期分区、快照变化拒绝执行、定时 dry_run/approve/auto 三种模式触发。
