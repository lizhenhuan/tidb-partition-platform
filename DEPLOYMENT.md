# TiDB 分区表历史分区清理平台 — 环境搭建与部署文档

版本：v1.2.0（2026-12-18）

## 1. 交付物与架构

平台为单个 Go 可执行文件，前端页面已内嵌，无需额外部署 Nginx 或 Node。

- 浏览器/接口访问：`http://<服务器IP>:18080`
- 平台直连 TiDB：读取 `information_schema` 元数据、执行 `ALTER TABLE ... DROP PARTITION`、读写控制面库 `partition_admin`
- 控制面系统表与业务表位于同一个 TiDB 集群的独立 schema `partition_admin`
- 平台登录账号保存在 TiDB 表 `partition_admin.platform_user`（密码 bcrypt 哈希）

发布包内容（按 CPU 架构区分 linux-amd64 / linux-arm64）：

```
partition-platform                  # 可执行文件（v1.2.0）
schema.sql                          # 控制面系统表建表 SQL（全新初始化）
partition-platform.env.example      # 环境变量样例
partition-platform.service          # systemd 服务文件
init_db.sh                          # 手动初始化系统表脚本
grant_example.sql                   # TiDB 账号授权示例
demo_seed.sql                       # 可选演示数据（db1~db4）
gen_demo_sql.js                     # 可选演示数据生成脚本（需要 Node）
DEPLOYMENT.md                       # 本文档
README.md                           # 项目说明
```

从旧版本升级的场景另需源码仓库中的升级脚本：
- `migrations/upgrade_v1.0.0_to_v1.1.0.sql` — 补充 v1.1.0 新增列（无 `ALTER partition_admin` 权限时由 DBA 手工执行）；
- `migrations/upgrade_v1.1.0_to_v1.2.0.sql` — 创建预创建计划表、为 `execution_log` 增加 `plan_type` 列/索引，并将存量含旧版 add 项的待确认清理计划置为 `expired`。

v1.2.0 相对 v1.1.0 的主要变化：
- **分区预创建与分区清理完全拆分**：「预创建分区」成为独立菜单页面，不再使用保留策略配置和定时任务；现场勾选数据库 schema（默认全选）、输入目标日期（必须晚于今天），自动扫描所选库下全部 `RANGE` / `RANGE COLUMNS` 时间分区表（忽略 `HASH` / `LIST`），自动识别时间语义与日/周/月/年粒度，补齐缺失分区且不限制数量；
- 控制面表新增 `partition_precreate_plan`、`partition_precreate_item`，`execution_log` 新增 `plan_type` 字段区分清理（`drop`）与预创建（`precreate`）；旧版含 add 项的待确认清理计划在升级时置为 `expired`，确认执行时也会拒绝；
- 新增可选环境变量 `PRECREATE_REQUIRE_SECOND_REVIEW`（预创建确认双人复核，默认关闭）；
- 新增页面切换 loading 遮罩，首次打开「预创建分区」加载大量分区表信息时给出明显提示；
- 清理配置与清理计划中不再出现预建字段/预建项；定时任务仅执行过期分区清理。

v1.1.0 相对 v1.0.0 的主要变化（保留说明）：
- 保留策略新增「预建未来分区」（`precreate_interval` / `precreate_ahead`），v1.2.0 已迁移为独立预创建页面；
- 兼容 TiDB v6.5 ~ v9.0（v6.5 不支持 `REORGANIZE PARTITION`，带 MAXVALUE 的预建自动跳过并提示），详见 3.4 兼容性矩阵；
- 新增环境变量 `APP_NAME`（多项目部署时区分页面显示名称）与 `APP_TIMEZONE`（可配置调度/分区时区，默认 `Asia/Shanghai`），详见 4.2；
- 控制面表升级支持启动自动补列，并提供 v1.0.0 → v1.1.0 手工升级脚本，详见第 9 节。

## 2. 环境要求

| 项目 | 要求 |
| --- | --- |
| 操作系统 | Linux x86_64（amd64）或 Linux arm64；也提供 macOS 本地开发二进制 |
| TiDB | v6.5+（已验证 v6.5.12 / v7.1.6 / v7.5.8 / v8.1.2 / v8.5.1 / v8.5.8 / v9.0.0-beta.2，其中 v6.5 不支持 REORGANIZE PARTITION，详见 3.4 兼容性矩阵），标准 MySQL 协议端口可达 |
| 网络 | 平台服务器能访问 TiDB 端口（示例 4704，默认 4000）；用户浏览器能访问平台端口 18080 |
| 时区 | 平台内部按 `APP_TIMEZONE`（默认 `Asia/Shanghai`）计算分区边界；建议 TiDB 集群时区与之一致 |
| 外部依赖 | 后端无其他依赖；`mysql` 客户端仅在手动建表/导入演示数据时需要 |
| 资源 | 1C / 256MB 内存即可；主要消耗取决于 TiDB 元数据查询与 DDL |

## 3. TiDB 准备

### 3.1 准备平台专用账号（推荐，最小权限）

使用 DBA/root 账号登录 TiDB，按 `grant_example.sql` 创建账号并授权（替换用户名、密码、业务库名）：

```sql
CREATE USER 'partition_mgr'@'%' IDENTIFIED BY 'ChangeMe_StrongPwd';

-- 控制面库：读写配置/清理计划/预创建计划/日志/审计/调度/锁/用户表；启动自动建表与升级表结构还需 CREATE、ALTER
GRANT ALL PRIVILEGES ON `partition_admin`.* TO 'partition_mgr'@'%';

-- 每个需要清理或预创建的业务库：需要 SELECT（读表结构/分区元数据、检查 MAXVALUE 是否为空）、ALTER（DROP / ADD / REORGANIZE PARTITION）与 DROP（删除分区）
GRANT SELECT, ALTER, DROP ON `db1`.* TO 'partition_mgr'@'%';
GRANT SELECT, ALTER, DROP ON `db2`.* TO 'partition_mgr'@'%';
GRANT SELECT, ALTER, DROP ON `db3`.* TO 'partition_mgr'@'%';
GRANT SELECT, ALTER, DROP ON `db4`.* TO 'partition_mgr'@'%';

-- 可选：显式授予 information_schema 查询权限（TiDB 支持）
GRANT SELECT ON `information_schema`.* TO 'partition_mgr'@'%';
```

注意事项：
- 平台通过 TiDB 读取 `information_schema.partitions/tables/columns`，TiDB 会按账号对目标表的权限过滤元数据可见性；因此业务库至少要有 `SELECT` 权限。
- 不需要访问 TiKV 或 SSH TiDB 服务器，只需要 TiDB SQL 端口。
- 平台不要求修改特殊 TiDB 参数；但必须保证 `information_schema.partitions` 可查询（TiDB 原生支持，含 `PARTITION_DESCRIPTION`、`TIDB_PARTITION_ID` 等字段）。
- 如果账号密码包含特殊字符，建议先在 DSN 中测试连接；为降低转义问题，建议使用字母数字加 `_` `@` 以外的简单强密码，或在测试环境验证后再用于生产。

### 3.2 初始化系统表（二选一）

**方式 A：平台启动时自动初始化（推荐）**

使用具备权限的账号后直接启动平台，程序会自动执行内嵌的 `schema.sql`：
- `CREATE DATABASE IF NOT EXISTS partition_admin`
- 创建全部控制面表（IF NOT EXISTS）
- 若 `platform_user` 为空，自动写入 3 个默认账号（见 3.3）
- 若 `schedule_config` 无记录，自动写入默认定时配置（启用=0，mode=approve，cron=`0 2 * * *`，时区默认 Asia/Shanghai，启动时会同步为 `APP_TIMEZONE` 配置值）
- 从旧版本升级时，启动会自动创建缺失的新表（`partition_precreate_plan` / `partition_precreate_item`），检查 `information_schema.columns` 对缺失的列执行普通 `ALTER TABLE ... ADD COLUMN`（`precreate_interval`、`precreate_ahead`、`action`、`plan_type`），并对缺失索引执行 `ALTER TABLE ... ADD KEY idx_plan_type_plan (plan_type, plan_id)`。如使用最小权限账号（无 `CREATE/ALTER partition_admin` 权限），请先由 DBA 执行 `migrations/upgrade_v1.0.0_to_v1.1.0.sql` 和/或 `migrations/upgrade_v1.1.0_to_v1.2.0.sql`（见第 9 节）。**注意**：若建索引在 TiDB 上因 fast reorg / 临时空间不足失败，`EnsureSchema` 会使进程退出；可由 DBA 手工执行 `ALTER TABLE partition_admin.execution_log ADD KEY idx_plan_type_plan (plan_type, plan_id)`（必要时临时关闭 dist task / fast reorg）后重启。

**方式 B：DBA 预初始化系统表**

先由 DBA 使用 root 或有建库权限的账号手动执行：

```bash
# 方式 1：使用脚本
TIDB_HOST=192.168.2.1 TIDB_PORT=4704 TIDB_ROOT_USER=root TIDB_ROOT_PASSWORD='******' ./init_db.sh schema.sql

# 方式 2：直接使用 mysql 客户端
mysql -h 192.168.2.1 -P 4704 -u root -p < schema.sql
```

随后再给 `partition_mgr` 授予 `partition_admin.*` 权限并启动平台。若表已存在，平台启动时会跳过创建。

控制面表清单（全部位于 `partition_admin`）：

| 表名 | 用途 |
| --- | --- |
| `platform_user` | 平台登录用户（用户名、bcrypt 密码哈希、角色、启用状态） |
| `partition_retention_config` | 保留策略配置表（`table_schema`、`table_name`、`partition_retention_days`、`time_kind`、`max_drop_per_run` 等；旧版 `precreate_*` 列保留但清理流程不再使用） |
| `partition_drop_plan` | 清理计划主表（状态、触发方式、模式、快照哈希、操作人、时间） |
| `partition_drop_item` | 清理计划明细（截止时间、过期分区列表 JSON、生成 SQL、状态/耗时/错误；旧版计划可能保留 `action=add` 历史项） |
| `partition_precreate_plan` | 预创建计划主表（`PCP` 编号、目标日期、选中 schema、快照哈希、状态、生成人/确认人、时间） |
| `partition_precreate_item` | 预创建计划明细（表名、分区方法、时间语义、粒度、目标日期、待新增分区列表 JSON、SQL、状态/备注/错误/耗时） |
| `execution_log` | 每条执行 SQL 的日志（`plan_type` 区分 `drop`/`precreate`，SQL 文本、状态、影响分区数、耗时、错误） |
| `audit_log` | 操作审计日志（登录、配置变更、生成/确认/取消计划、调度变更等） |
| `schedule_config` | 定时任务配置（单行 id=1：cron、时区、模式、启停） |
| `cluster_lock` | 集群 DDL 执行租约锁，防止多副本/并发重复执行 |

### 3.3 默认账号与密码修改

首次自动初始化后的默认账号（角色权限见 README）：

| 用户名 | 默认密码 | 角色 |
| --- | --- | --- |
| admin | admin123 | admin（全部权限） |
| operator | operator123 | operator（配置变更、确认执行、调度配置） |
| viewer | viewer123 | viewer（只读） |

**生产环境务必修改默认密码**。平台二进制内置改密命令（读取环境变量 `TIDB_DSN`）：

```bash
# 示例：修改 admin 密码
TIDB_DSN='partition_mgr:ChangeMe_StrongPwd@tcp(192.168.2.1:4704)/?parseTime=true&loc=Asia%2FShanghai' \
  /opt/partition-platform/partition-platform reset-password admin 'YourNewStrongPassword'

# 如忘记密码，用有 partition_admin 写权限的 TiDB 账号执行同一命令即可
```

修改后立即生效（下次登录使用新密码），无需重启服务。

### 3.4 业务分区表要求

平台首版支持 `RANGE` / `RANGE COLUMNS` 分区表，且分区边界必须是可识别的时间语义：

| `time_kind` | 说明 |
| --- | --- |
| `auto`（默认） | 自动识别：`DATE/DATETIME/TIMESTAMP` 列 → datetime；整型边界 8 位 → `yyyymmdd`，10 位 → `epoch_seconds`，13 位 → `epoch_millis`；表达式 `TO_DAYS(col)`、`UNIX_TIMESTAMP(col)` 自动识别 |
| `datetime` | 边界为 `'YYYY-MM-DD'` 或 `'YYYY-MM-DD HH:MM:SS'` 字符串 |
| `epoch_seconds` | 边界为 10 位 Unix 秒时间戳（整型列） |
| `epoch_millis` | 边界为 13 位 Unix 毫秒时间戳（整型列） |
| `yyyymmdd` | 边界为 8 位整数，如 `20261217` |
| `to_days` | 分区表达式为 `TO_DAYS(col)` |

不支持的场景（预览时会标记为 `skipped` 并展示原因，不会执行 DDL）：非分区表、`LIST/LIST COLUMNS/HASH/KEY` 分区、子分区、非时间语义分区表达式、无法解析的边界、边界非单调等。

#### 分区预创建（v1.2.0 独立功能）

分区预创建已从保留策略配置和定时任务中完全拆分，位于独立菜单「预创建分区」：

- 不需要任何配置表；页面现场勾选数据库 schema（默认全选，可取消/全选/全不选/反选），输入目标日期（`YYYY-MM-DD`，必须晚于今天），目标日期语义为覆盖到该日期当天结束。
- 自动扫描所选 schema 下全部 `RANGE` / `RANGE COLUMNS` 时间分区表（忽略 `HASH` / `LIST`），每库可展开查看表清单与识别规则（日/周/月/年分区等）；首次加载分区表信息较多时页面会显示 loading 遮罩。
- 自动识别时间语义与日/周/月/年粒度（年粒度使用 4 位命名），不限制单表预建分区数量；无法识别时间语义/粒度的表标记 `skipped` 并给出原因。
- 生成待确认计划（`PCP` 编号）→ 人工核对每张表新增分区范围与 SQL → 确认执行；也可取消计划。确认时按计划冻结的目标日期重新读取元数据并比对快照，元数据变化则计划置 `expired`；执行前获取 `cluster_ddl` 锁，与清理任务互斥。
- 可选双人复核：设置环境变量 `PRECREATE_REQUIRE_SECOND_REVIEW=true`（或 `1`/`yes`）后，确认执行人不能与计划生成人相同。
- 审计动作为 `precreate_*`；执行日志通过 `execution_log.plan_type='precreate'` 区分，页面「执行日志」可按类型筛选。
- 定时任务仅触发过期分区清理，不再包含预建项；旧版含 add 项的待确认清理计划在升级脚本中置为 `expired`，确认执行时也会拒绝。

| 表的现状 | 生成的 SQL | 说明 |
| --- | --- | --- |
| 无 MAXVALUE 分区 | `ALTER TABLE ... ADD PARTITION (PARTITION ... VALUES LESS THAN (...), ...)` | 所有 TiDB 版本均支持 |
| 最后一个分区为 **空的** MAXVALUE 分区 | `ALTER TABLE ... REORGANIZE PARTITION pmax INTO (..., PARTITION pmax VALUES LESS THAN MAXVALUE)` | 需 TiDB v7.0+；拆分空分区不涉及数据重写 |
| MAXVALUE 分区为空但 TiDB < v7.0 | 不生成，标记 `skipped` | 平台通过 `SELECT VERSION()` 识别版本并提示人工处理/升级；无 MAXVALUE 的表在 v6.5 上仍可 `ADD PARTITION` |
| MAXVALUE 分区中 **已有数据** | 不生成，标记 `skipped` | 拆分会重写数据，需 DBA 评估后人工处理 |
| 不可识别时间语义/粒度、多列 `RANGE COLUMNS` 等 | 不生成，标记 `skipped` 并给出原因 | 需人工处理或调整表结构 |

- 新边界从最后一个非 MAXVALUE 分区的上界开始按粒度递推，边界字面量格式（日期 / 日期时间 / 秒 / 毫秒 / YYYYMMDD / TO_DAYS）与已有分区保持一致。
- 粒度根据最后两个分区边界的间隔识别（1 天 / 7 天 / 1 个月 / 1 年）；识别失败时该表标记 `skipped`。
- 分区名沿用最后一个分区的命名规则：识别 `前缀 + YYYYMMDD`、`前缀 + YYYYMM` 或 `前缀 + YYYY`，并判断日期取的是分区下界还是上界（如 `p20261217 VALUES LESS THAN ('2026-12-18')` 视为按下界命名）；无法识别时使用 `p` + 下界日期。生成的名称与已有分区重名时跳过并提示（不区分大小写）。
- 暂不支持多列 `RANGE COLUMNS(a, b)` 表的自动预创建（标记 `skipped`，不会执行 DDL）。
- 检查 MAXVALUE 分区是否为空失败（如缺少 `SELECT` 权限、超时）时，该表标记 `skipped` 并给出原因，不影响其他表。
- 预创建执行需要业务库的 `ALTER` 权限，检查 MAXVALUE 是否为空需要 `SELECT` 权限（见 3.1 示例）；预创建页面扫描 schema 也依赖账号对业务库的 `SELECT` 权限。

#### TiDB 版本兼容性矩阵（v1.1.0）

使用 `scripts/compat_matrix.py` 在各版本 unistore 单机 tidb-server 上执行同一套端到端用例：v1.0.0 控制面表升级（启动自动补列、重复启动幂等）、日/周/月粒度与 datetime / epoch 秒 / epoch 毫秒 / YYYYMMDD / TO_DAYS 边界的预建、ADD PARTITION、REORGANIZE 拆分空 MAXVALUE、MAXVALUE 有数据跳过、过期分区清理、执行后再次预览为 noop、预览后元数据变化（清理项变化整单失效 / 仅预建项变化只跳过预建）。

| TiDB 版本 | 结果 | 说明 |
| --- | --- | --- |
| v6.5.12 | 通过 | 不支持 REORGANIZE PARTITION：带 MAXVALUE 的表预建自动跳过并提示；其余功能正常 |
| v7.1.6 | 通过 | 全部功能 |
| v7.5.8 | 通过 | 全部功能 |
| v8.1.2 | 通过 | 全部功能 |
| v8.5.1 | 通过 | 全部功能 |
| v8.5.8 | 通过 | 全部功能（测试时社区版最新 GA） |
| v9.0.0-beta.2（nightly） | 通过 | 全部功能 |

- 各版本均不存在 `tidb_enable_reorganize_partition` 之类的开关，REORGANIZE PARTITION 在 v7.0+ 默认可用。
- 控制面升级不依赖 `ADD COLUMN IF NOT EXISTS`：启动时查询 `information_schema.columns/statistics`，缺列/缺索引时才执行普通 `ALTER TABLE ... ADD COLUMN/ADD KEY`；DBA 手工升级请执行 `migrations/upgrade_v1.0.0_to_v1.1.0.sql` 与 `migrations/upgrade_v1.1.0_to_v1.2.0.sql`（已存在列/索引时跳过对应语句），`schema.sql` 仅用于全新初始化。
- 矩阵基于 unistore 单机模式验证 SQL/DDL 语义兼容性；生产（PD + TiKV 集群）上 DDL 为异步执行，建议上线前在预发集群再走一遍预览 → 确认流程。
- 复现：`OLD_BIN=<v1.0.0 二进制> NEW_BIN=<当前二进制> python3 scripts/compat_matrix.py v6.5.12 v7.1.6 v7.5.8 v8.1.2 v8.5.8`（需先 `tiup install tidb:<版本>`，依赖 pymysql）。

TiDB 建分区表注意：主键/唯一索引必须包含分区列（否则报错 1503/8264）。示例：

```sql
-- 日分区（按天，保留 180 天）
CREATE TABLE db1.t1 (
  id BIGINT NOT NULL AUTO_INCREMENT,
  created_at DATETIME NOT NULL,
  payload VARCHAR(64),
  PRIMARY KEY (id, created_at),
  KEY idx_created (created_at)
) PARTITION BY RANGE COLUMNS(created_at) (
  PARTITION p20261216 VALUES LESS THAN ('2026-12-17 00:00:00'),
  PARTITION p20261217 VALUES LESS THAN ('2026-12-18 00:00:00'),
  PARTITION pmax VALUES LESS THAN (MAXVALUE)
);

-- 周分区（每周一个分区，保留 30 天时通常保留约 5 个完整周分区）
-- 例：pW20261214 VALUES LESS THAN ('2026-12-21 00:00:00')

-- 月分区（每月一个分区，保留 180 天时通常保留约 7 个月分区）
-- 例：pM202612 VALUES LESS THAN ('2027-01-01 00:00:00')

-- 整型 epoch 秒分区
CREATE TABLE db4.t4 (
  id BIGINT NOT NULL AUTO_INCREMENT,
  ts BIGINT NOT NULL,
  payload VARCHAR(64),
  PRIMARY KEY (id, ts),
  KEY idx_ts (ts)
) PARTITION BY RANGE (ts) (
  PARTITION pT202612 VALUES LESS THAN (1798732800),
  PARTITION pmax VALUES LESS THAN (MAXVALUE)
);
```

### 3.5 可选：导入演示数据

用于客户环境验收/演示，执行前确认不会影响现网库（`demo_seed.sql` 会 `DROP DATABASE IF EXISTS db1~db4` 并重建）：

```bash
mysql -h 192.168.2.1 -P 4704 -u root -p < demo_seed.sql
```

导入后包含 4 张演示表，且已包含过期分区：
- `db1.t1`：2026-05-01 ~ 2026-12-31 日分区 + MAXVALUE
- `db2.t2`：2026-09-07 ~ 2026-12-28 周分区 + MAXVALUE
- `db3.t3`：2025-07 ~ 2026-12 月分区 + MAXVALUE
- `db4.t4`：2025-07 ~ 2026-12 月分区（整型 epoch 秒）+ MAXVALUE

真实业务环境不需要导入演示数据，直接在页面新增配置即可。

## 4. 部署步骤（Linux + systemd）

### 4.1 安装目录与账号

```bash
sudo useradd -r -s /sbin/nologin partition || true
sudo mkdir -p /opt/partition-platform /etc/partition-platform
sudo tar -xzf partition-platform-1.2.0-linux-amd64.tar.gz -C /opt/partition-platform --strip-components=1
sudo chmod +x /opt/partition-platform/partition-platform /opt/partition-platform/init_db.sh
```

（arm64 机器请使用 linux-arm64 发布包，步骤相同。）

### 4.2 配置环境变量

```bash
sudo cp /opt/partition-platform/partition-platform.env.example /etc/partition-platform/partition-platform.env
sudo vi /etc/partition-platform/partition-platform.env
sudo chmod 600 /etc/partition-platform/partition-platform.env
```

必须修改的配置：

| 变量 | 必填 | 说明 |
| --- | --- | --- |
| `TIDB_DSN` | 是 | TiDB 连接串，格式 `user:password@tcp(host:port)/?parseTime=true&loc=Asia%2FShanghai&timeout=5s&readTimeout=60s&writeTimeout=60s`。**必须保留 `parseTime=true`，且 `loc` 需与 `APP_TIMEZONE` 一致**；程序默认值指向演示地址 192.168.2.1，客户环境必须覆盖 |
| `ADDR` | 否 | 监听地址，默认 `:8080`；发布包样例为 `:18080` |
| `APP_NAME` | 否 | 页面左上角与浏览器标题显示的项目名称，默认 `TiDB 分区管理平台`；多项目部署时按项目分别配置，如 `TiDB 分区管理平台-项目一` |
| `APP_TIMEZONE` | 否 | 调度与分区边界计算使用的时区（IANA 时区名称），默认 `Asia/Shanghai`；多项目部署时按项目配置，如 `America/New_York`（需同时将 `TIDB_DSN` 中 `loc` 改为对应 URL 编码值 `America%2FNew_York`） |
| `SESSION_SECRET` | 建议 | 登录 Cookie HMAC 签名密钥；建议 32 位以上随机串。不设置则每次启动随机生成，重启后需重新登录 |
| `PRECREATE_REQUIRE_SECOND_REVIEW` | 否 | 预创建确认是否要求双人复核；默认 `false`，设为 `true`（或 `1`/`yes`）后确认执行人不能与计划生成人相同 |

生成随机密钥示例：`openssl rand -hex 32`。

注意事项：
- `APP_NAME` 仅在页面渲染（浏览器标题、登录页标题、左上角侧边栏）时使用，修改后重启服务生效；留空或未配置时默认 `TiDB 分区管理平台`。
- `APP_TIMEZONE` 必须是合法的 IANA 时区名称（如 `Asia/Shanghai`、`America/New_York`、`UTC`）；非法值会导致进程启动失败并记录 `invalid APP_TIMEZONE` 日志。修改时需同步调整 `TIDB_DSN` 中的 `loc`（URL 编码，如 `America%2FNew_York`），否则数据库时间与平台计算时区会不一致。
- `PRECREATE_REQUIRE_SECOND_REVIEW` 为可选安全加固项，修改后重启服务生效；开启后建议至少保留两个 `operator`/`admin` 账号用于生成与确认分离。
- 多项目部署建议：每个项目独立一套进程与配置文件（如 `/etc/partition-platform/project-a.env`），分别设置不同的 `APP_NAME`（页面区分）、`ADDR`（监听端口）、`TIDB_DSN` 和 `APP_TIMEZONE`；如共用同一 TiDB 集群的控制面库，需确认 `partition_admin` 与业务库权限互不冲突。

### 4.3 初始化系统表

- 如果使用 root 或具备建库权限的账号：首次启动会自动建库建表并写入默认用户，可跳过本步。
- 如果使用最小权限账号：先用 DBA/root 执行 `init_db.sh` 或 `schema.sql`（见 3.2），确保 `partition_admin` 下所有表已创建。

### 4.4 安装并启动 systemd 服务

```bash
sudo cp /opt/partition-platform/partition-platform.service /etc/systemd/system/
sudo chown -R partition:partition /opt/partition-platform
sudo systemctl daemon-reload
sudo systemctl enable --now partition-platform
sudo systemctl status partition-platform
```

查看日志（JSON 结构化日志，含每条执行 SQL）：

```bash
sudo journalctl -u partition-platform -f
# 或最近 200 行
sudo journalctl -u partition-platform -n 200 --no-pager
```

### 4.5 手工启动（不使用 systemd 时）

```bash
cd /opt/partition-platform
set -a
. /etc/partition-platform/partition-platform.env
set +a
./partition-platform
```

或后台运行：`nohup ./partition-platform >> /var/log/partition-platform.log 2>&1 &`。

### 4.6 防火墙/反向代理

- 放通平台端口（示例 18080）供运维浏览器访问；如只允许内网访问，在安全组/iptables 限制来源。
- 如需 HTTPS，可在前面加 Nginx 反向代理到 `http://127.0.0.1:18080`，无需修改平台配置（平台使用同源 Cookie）。

## 5. 启动后验证

### 5.1 健康检查

```bash
curl -s http://127.0.0.1:18080/api/health
# 期望：{"status":"ok","time":"2026-12-17 15:xx:xx"}
```

### 5.2 页面访问

浏览器打开 `http://<服务器IP>:18080`，使用 `admin / admin123` 登录（生产请先改密）。

### 5.3 接口冒烟（可选）

```bash
# 登录并保存 Cookie
curl -c /tmp/pp.cookies -X POST http://127.0.0.1:18080/api/login \
  -H 'Content-Type: application/json' -d '{"username":"admin","password":"admin123"}'

# 查看配置
curl -s -b /tmp/pp.cookies http://127.0.0.1:18080/api/configs

# 新增一条配置（表需真实存在且为 RANGE/RANGE COLUMNS 分区表）
curl -s -b /tmp/pp.cookies -X POST http://127.0.0.1:18080/api/configs \
  -H 'Content-Type: application/json' \
  -d '{"table_schema":"db1","table_name":"t1","partition_retention_days":180,"remark":"日分区演示"}'

# 生成清理计划（只读，不执行 DDL）
curl -s -b /tmp/pp.cookies -X POST http://127.0.0.1:18080/api/plans/preview \
  -H 'Content-Type: application/json' -d '{}'

# 确认执行（真实执行 DROP PARTITION，替换 {plan_id}）
curl -s -b /tmp/pp.cookies -X POST http://127.0.0.1:18080/api/plans/{plan_id}/confirm

# 查看计划执行 SQL 日志
curl -s -b /tmp/pp.cookies http://127.0.0.1:18080/api/plans/{plan_id}/logs

# 预创建：查看可选 schema 与库下表清单；生成计划（只读，不执行 DDL）
curl -s -b /tmp/pp.cookies http://127.0.0.1:18080/api/precreate/schemas
curl -s -b /tmp/pp.cookies -X POST http://127.0.0.1:18080/api/precreate/plans/preview \
  -H 'Content-Type: application/json' -d '{"schemas":["db1"],"target_date":"2027-01-31"}'

# 预创建：确认执行（替换 {precreate_plan_id}；如开启双人复核需换另一账号）
curl -s -b /tmp/pp.cookies -X POST http://127.0.0.1:18080/api/precreate/plans/{precreate_plan_id}/confirm
```

### 5.4 验收步骤

1. 登录 → 确认页面标题、左上角项目名显示为 `APP_NAME` 配置值（未配置时为 `TiDB 分区管理平台`）。
2. 「配置管理」新增/确认 4 条演示策略（`db1.t1 180`、`db2.t2 30`、`db3.t3 180`、`db4.t4 180`）。
3. 点击「生成清理计划」→ 在「清理计划」页检查每张表的截止时间、过期分区名与上下界、预估行数及生成的 SQL（截止时间应使用 `APP_TIMEZONE` 对应时区）。
4. 点击「确认执行」→ 二次确认后执行；结果状态应为 `success`，每张表显示耗时；「执行日志」可看到每张表完整 SQL 记录。
5. 再次生成计划应显示「无需清理/无过期分区」（演示预期：db1 保留约 180~181 天，db2 保留约 5 个完整周即 30~35 天，db3/db4 保留 7 个月即 180~210 天；`pmax` 永不删除）。
6. **预创建分区验收**：进入独立菜单「预创建分区」，确认页面显示 loading 后可加载 schema 列表及各库表清单（可展开/收起）；选择一个数据库并输入目标日期（如明天之后的日期）点击「生成预创建计划」，确认出现 `PCP` 计划、各表待新增分区及 `ADD PARTITION` 或 `REORGANIZE PARTITION` SQL；点击「确认执行」后 `SHOW CREATE TABLE db1.t1` 应看到新增分区；再次生成计划应为 `noop`/无需处理。带 MAXVALUE 的表在 TiDB v6.5 上应标记 `skipped` 并提示不支持 `REORGANIZE PARTITION`，MAXVALUE 已有数据时应标记 `skipped` 并提示人工处理。若开启 `PRECREATE_REQUIRE_SECOND_REVIEW=true`，确认人需与生成人不同。
7. 「定时任务」页可修改 cron（默认 `0 2 * * *`，时区由 `APP_TIMEZONE` 配置）、模式（dry_run / approve / auto）、启停，并可点击「立即触发一次」验证（计划仅包含过期分区的清理项，不再包含预建项）。

## 6. 定时任务与日志说明

- 调度时区由 `APP_TIMEZONE` 配置（默认 `Asia/Shanghai`）；默认每天 02:00 执行，初始为**停用**状态，需在页面启用。
- 定时任务与手动「生成清理计划」走同一套逻辑，**仅处理过期分区的清理项（drop）**；分区预创建不接入定时任务，请到「预创建分区」页面手工操作。
- 模式：
  - `dry_run`：只生成计划并记录 `execution_log`（状态 dry_run）与 JSON 日志中的 SQL，不执行 DDL；
  - `approve`：生成待确认计划，人工在页面确认后执行；
  - `auto`：生成计划后直接执行 DDL 并写执行日志。
- 日志去向：
  - 标准输出（JSON）：systemd 下由 `journalctl -u partition-platform` 收集，包含 `drop partition sql`、`precreate partition ddl`、`dry_run drop partition sql`、`scheduled run triggered`、HTTP 请求日志；
  - 数据库执行日志：`partition_admin.execution_log`（`plan_type` 区分 `drop`/`precreate`，页面可按类型筛选）；
  - 操作审计：`partition_admin.audit_log`（清理 `*_plan` 与预创建 `precreate_*` 动作）。
- 多副本/并发保护：确认执行前通过 `partition_admin.cluster_lock` 获取租约锁（120 秒），同一时刻只允许一个执行者；页面手动执行与定时任务共用该锁。

## 7. 运维与故障排查

| 现象 | 排查/处理 |
| --- | --- |
| 服务启动失败或反复重启 | `journalctl -u partition-platform -n 200`；重点检查 `TIDB_DSN` 网络连通性、账号密码、TiDB 端口 |
| 启动失败，日志含 `ensure schema failed` / `升级控制面` | 新版本启动会自动建表、补列和建索引；确认账号对 `partition_admin` 有 CREATE/ALTER 权限。若为建索引 `idx_plan_type_plan` 失败（如 TiDB fast reorg / 临时空间不足），由 DBA 手工执行 `ALTER TABLE partition_admin.execution_log ADD KEY idx_plan_type_plan (plan_type, plan_id)` 后重启，或执行 `migrations/upgrade_v1.1.0_to_v1.2.0.sql` |
| `/api/health` 无响应 | `systemctl status partition-platform`、`ss -lntp | grep 18080`；确认 `ADDR` 未被占用 |
| 无法登录/重启后需重新登录 | 默认账号密码是否改过；未设置 `SESSION_SECRET` 时重启会失效旧会话 |
| 新增配置提示「表不存在/不是分区表/不支持的分区类型」 | 用 `SHOW CREATE TABLE db.t` 核对表名、是否为 RANGE/RANGE COLUMNS 分区；确认 TiDB 账号有该库 SELECT 权限 |
| 预览状态为 `skipped`，提示解析边界失败 | 分区边界语义超出自动识别范围，在配置编辑中选择正确的 `time_kind`（datetime/epoch_seconds/epoch_millis/yyyymmdd/to_days） |
| 确认执行提示「分区元数据已变化，请重新生成清理计划」 | 预览后分区被其他操作修改，属于保护机制；重新点击「生成清理计划」后再确认 |
| 确认执行提示「已有清理任务正在执行」 | 另一计划或定时任务正在执行；等待其完成。若异常退出，`cluster_lock` 中租约最多 120 秒后自动失效 |
| 执行失败 `Error 1142 / command denied` | 平台 TiDB 账号缺少目标库 `ALTER/DROP` 权限，重新授权 |
| 定时任务未触发 | 「定时任务」页确认已启用、cron 表达式为 5 段（分 时 日 月 周）、查看 `next_run` 和 `journalctl` 中 `scheduled run triggered` |
| 分区边界/时间显示时区不对 | 平台时区由 `APP_TIMEZONE` 决定（默认 `Asia/Shanghai`）；请确认服务器、TiDB 时区以及 `TIDB_DSN` 中的 `loc` 参数与之一致 |
| 启动失败，日志提示 `invalid APP_TIMEZONE` | `APP_TIMEZONE` 不是合法的 IANA 时区名；改为 `Asia/Shanghai` 等合法名称，并同步修改 `TIDB_DSN` 的 `loc` |
| 页面左上角/浏览器标题项目名不对 | 检查 env 中 `APP_NAME` 是否已设置并重启服务；不配置时默认 `TiDB 分区管理平台` |
| 首次打开「预创建分区」较慢 | 平台会扫描所选库的全部分区表元数据，分区表较多时首次加载耗时较长；页面会显示 loading 提示，等待即可（加载完成后可展开/收起各库表清单） |
| 预创建确认提示「已开启预创建双人复核，确认人不能与计划生成人相同」 | 环境变量 `PRECREATE_REQUIRE_SECOND_REVIEW=true` 已开启，请换另一位 operator/admin 账号确认，或关闭该配置后重启 |
| 预创建项 `skipped`：`MAXVALUE 分区 ... 中已有数据` | 拆分已有数据的 MAXVALUE 分区会重写数据；DBA 评估后人工处理（如清理数据或手工重新分区） |
| 预创建项 `skipped`：`当前 TiDB 版本 ... 低于 v7.0，不支持 REORGANIZE PARTITION` | TiDB v6.5 不支持 `REORGANIZE PARTITION`；升级 TiDB 到 v7.0+，或对无 MAXVALUE 的表改用 `ADD PARTITION`/人工预建 |
| 预创建项 `skipped`：`检查 MAXVALUE 分区是否为空失败` / `检查 TiDB 版本失败` | 确认平台账号对业务库有 `SELECT` 权限、TiDB 连接正常；平台在无法确认时会保守跳过该表 |
| 预创建项 `skipped`：`生成的分区名 ... 与已有分区重名` / `暂不支持多列 RANGE COLUMNS` / 无法识别粒度 | 检查分区命名规则或人工预建；多列 `RANGE COLUMNS(a,b)` 暂不支持自动预创建 |
| 预创建页面提示「目标日期必须晚于今天」 | 目标日期需为 `YYYY-MM-DD` 且晚于当前日期（按 `APP_TIMEZONE` 计算） |
| 清理计划确认提示「该计划包含旧版预创建项」 | 旧版待确认清理计划仍含 `add` 项，已被置为 `expired`/拒绝执行；重新生成清理计划即可 |
| 手工执行升级脚本报错 `Duplicate column name` / `Duplicate key name` | 目标列/索引已存在（可能平台已自动升级成功），跳过对应语句即可；升级脚本可重复执行（含条件判断的语句除外） |

日常备份建议：定期备份控制面 schema：

```bash
mysqldump -h 192.168.2.1 -P 4704 -u root -p --databases partition_admin > partition_admin_$(date +%F).sql
```

## 8. 安全建议

- 首次部署后立即执行 `reset-password` 修改 admin / operator / viewer 默认密码，或禁用不用的账号。
- 设置强随机 `SESSION_SECRET`，环境变量文件权限保持 `600`。
- TiDB 使用最小权限专用账号（不要用 root 长期运行）。
- 平台端口仅对运维网段开放；公网访问请前置 HTTPS 反向代理与访问控制。
- `DROP PARTITION` 删除的数据不可恢复：坚持先预览分区范围与 SQL、人工确认；生产初期建议使用 `dry_run` / `approve` 模式，验证稳定后再评估 `auto`。
- 平台配置变更、计划生成/确认/取消、调度变更均有审计日志，建议随控制面库一并备份。

## 9. 停止/升级/卸载

```bash
# 停止
sudo systemctl stop partition-platform
# 升级：替换二进制后重启（配置与数据在 TiDB，不会丢失）
# v1.1.0 → v1.2.0 升级步骤（预创建拆分）：
# 1) 备份控制面库
# 2) 如使用最小权限账号（无 ALTER partition_admin 权限），先执行：
#      mysql -h <tidb-host> -P <port> -u root -p < migrations/upgrade_v1.1.0_to_v1.2.0.sql
#    脚本会创建 partition_precreate_plan/item、为 execution_log 增加 plan_type，并将存量含 add 项的待确认清理计划置为 expired
# 3) 用 v1.2.0 发布包替换 /opt/partition-platform 下文件（保留 /etc 下 env 配置）；可同步新增可选配置
#      PRECREATE_REQUIRE_SECOND_REVIEW=false（设为 true 开启预创建双人复核）
# 4) 重启并验证 /api/health、「预创建分区」页面可加载 schema 列表，清理配置与清理计划中不再出现预建项
#
# v1.0.0 → v1.1.0 升级步骤：
# 1) 备份控制面库（见第 7 节 mysqldump 示例）
# 2) 如使用最小权限账号（无 ALTER partition_admin 权限），先由 DBA 执行一次升级脚本：
#      mysql -h <tidb-host> -P <port> -u root -p < migrations/upgrade_v1.0.0_to_v1.1.0.sql
#    如账号有 ALTER 权限，可直接启动新版本，平台会查询 information_schema 并自动补列
# 3) 用 v1.1.0 发布包替换 /opt/partition-platform 下文件（保留 /etc 下 env 配置）
# 4) 可选：在 env 中新增 APP_NAME（多项目区分）；APP_TIMEZONE 默认 Asia/Shanghai，
#    如修改需同步调整 TIDB_DSN 的 loc 参数
# 5) 启动服务并验证 /api/health、页面名称、预建配置项（见 5.4）
sudo systemctl restart partition-platform
# 卸载服务（保留 TiDB 中的控制面数据）
sudo systemctl disable --now partition-platform
sudo rm -f /etc/systemd/system/partition-platform.service
sudo systemctl daemon-reload
```

## 10. 版本与验证记录

- v1.0.0：Go 单体后端 + 内嵌前端；控制面系统表位于 TiDB `partition_admin`；支持配置管理、计划预览、人工确认执行、执行/审计日志、定时任务（dry_run/approve/auto）、RBAC、租约锁与快照防变更。
- v1.1.0：新增「预建未来分区」：保留策略支持预建粒度与提前预建数量，计划中生成 ADD PARTITION / REORGANIZE PARTITION（拆分空 MAXVALUE 分区）SQL，与清理共用确认、快照校验与定时流程；控制面表新增 `precreate_interval`、`precreate_ahead`、`action` 列（自动升级）。新增 `APP_NAME`（页面标题/项目名可配置，默认 `TiDB 分区管理平台`）与 `APP_TIMEZONE`（调度与分区边界时区可配置，默认 `Asia/Shanghai`）。已在 TiDB v8.5.1 验证：日（RANGE COLUMNS）、月（RANGE COLUMNS + 空 MAXVALUE）、月（整型 epoch + 空 MAXVALUE）、周（TO_DAYS）预建执行成功，MAXVALUE 有数据时跳过，确认前元数据变化拒绝执行，v1.0.0 控制面表自动补列。多版本兼容性见 3.4「TiDB 版本兼容性矩阵」（v6.5.12 / v7.1.6 / v7.5.8 / v8.1.2 / v8.5.1 / v8.5.8 / v9.0.0-beta.2 nightly 全部通过）。
- v1.0.0 已在 TiDB v7.1.9（192.168.2.1:4704）完成端到端验证：4 张演示表（日/周/月/整型 epoch）生成并执行 DROP PARTITION 成功；二次预览无过期分区；快照变化拒绝执行；定时三种模式触发成功；`go test ./...` 通过。
- v1.2.0：分区预创建与分区清理完全拆分——新增独立「预创建分区」页面/API，现场选择数据库与目标日期，自动扫描 RANGE / RANGE COLUMNS 时间分区表并识别日/周/月/年粒度，不限制预创建分区数量；控制面新增 `partition_precreate_plan` / `partition_precreate_item` 表与 `execution_log.plan_type` 字段/索引，提供 `migrations/upgrade_v1.1.0_to_v1.2.0.sql`；新增可选双人复核 `PRECREATE_REQUIRE_SECOND_REVIEW`；清理配置/计划移除预建字段与预建项，定时任务仅清理；新增页面切换 loading 遮罩与「预创建分区」库表清单展开/收起。`go test ./...`、`go vet ./...`、`go build`、`node --check web/app.js` 全部通过。
