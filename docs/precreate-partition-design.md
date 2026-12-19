# 分区预创建与分区删除拆分设计文档

- 日期：2026-12-18
- 项目：TiDB 分区表历史分区清理平台

## 1. 目标

将“分区预创建”从“分区删除（历史分区清理）”中彻底拆分，新增独立菜单页面，由人工现场选择库、输入目标日期后生成预创建计划，经人工审核确认后执行。

要点：

1. **独立菜单页面**：新增“预创建分区”页面，与“清理计划”平级。
2. **无配置表**：预创建不需要任何配置表，不使用 `partition_retention_config`，也不新增预创建配置表；库由用户在页面现场勾选。
3. **手工触发**：不接入定时调度，仅在页面手工点击生成计划。
4. **按库全量覆盖**：默认全选 TiDB 集群中所有可选的数据库 schema（排除系统库和控制面库），用户可手工取消任意库；对选中库下所有时间分区表预创建分区。`HASH` / `LIST` 分区表忽略。
5. **按时间驱动**：自动识别每张表的分区时间语义和粒度（日/周/月/年），用户输入目标日期（如 `2027-06-01`），按各表规则把所有缺失分区补到该日期。
6. **不限制分区数量**：不设单表分区数上限、不设提前创建个数；生成多少分区完全由“现有边界到目标日期的时间跨度”决定，分区数量由客户自行管理。
7. **完整审计日志与人工审核**：独立的预创建计划、预览、确认、执行、取消流程；操作全程记录审计日志、执行日志和应用日志。
8. **与删除完全隔离**：分区删除的配置、定时任务、计划不再生成预建项；预创建与删除仅在执行 DDL 时共用 `cluster_ddl` 租约锁，避免并发修改同一集群表元数据。

## 2. 现有实现需要移除的耦合

现有 v1.1.0 将预创建耦合在删除策略中：

- `partition_retention_config` 的 `precreate_interval`、`precreate_ahead` 字段；
- `service.Preview` 中为删除配置表追加 `action=add` 计划项的逻辑；
- 定时任务触发删除计划时一并生成/执行预建项；
- 清理配置、清理计划页面中的预建字段与 `add` 条目展示。

改造后：

- 保留策略表不再读写预建字段（列可暂时保留以兼容回滚，但不再生效，UI 移除）；
- 清理计划只包含 `action=drop`；
- 定时任务只清理过期分区，不再预建；
- 存量“待确认且含 add 项”的旧计划在升级脚本中置为 `expired`（条目置 `skipped`），确认接口兜底拒绝执行 add 项。

## 3. 页面与流程

### 3.1 “预创建分区”页面

1. **Schema 选择列表**：来自 `GET /api/precreate/schemas`，排除 `information_schema`、`mysql`、`performance_schema`、`METRICS_SCHEMA`、`INSPECTION_SCHEMA`、`partition_admin`；默认全部勾选，支持全选/全不选/反选；页面打开时仅返回每个库下 RANGE 分区表数量，不加载表级元数据。用户展开某个库时再调用 `GET /api/precreate/schemas/{schema}/tables` 延迟加载该库下各表的 RANGE 分区类型与时间粒度（按库批量查询元数据），避免首次渲染逐表加载导致卡顿。
2. **目标日期**：日期选择器（`YYYY-MM-DD`，按 `APP_TIMEZONE` 解释），必须晚于今天；不限制最大时间跨度。
3. **生成预创建计划**：选择库并输入日期后点击按钮，仅生成待确认计划（不执行 DDL），跳转计划详情审阅。
4. **计划详情审阅**：按库/表展示识别到的分区类型、时间语义、粒度、当前最大上界、待新增分区列表、生成的 SQL、状态与跳过原因。
5. **确认执行 / 取消**：`operator` / `admin` 人工确认后真实执行 DDL；`viewer` 只读。确认弹窗需明确提示将真实执行 DDL。
6. **历史计划**：独立列表展示预创建计划编号（`PCP...`）、目标日期、选中库、表数量、状态、生成人/确认人/时间，可查看详情与执行日志。
7. **日志页**：执行日志增加类型（清理/预创建）及筛选；审计日志展示预创建动作。

### 3.2 状态机

```
pending_confirm ──确认且元数据与预览一致──> executing ──> success / partial / failed
      │
      ├──确认时分区元数据变化──> expired（拒绝执行，需重新生成）
      ├──人工取消──────────────> canceled
      └──生成时全部无需新增────> noop
```

条目状态：`pending`（待执行）、`noop`（已覆盖目标日期）、`skipped`（不可预创建，附原因）、`success`、`failed`。

## 4. 候选表发现与规则识别

### 4.1 候选表发现

- 通过 `information_schema` 扫描所选 schema 下所有分区表；
- 仅保留 `RANGE` / `RANGE COLUMNS` 分区表；`HASH`、`LIST` 等直接忽略；
- 不依赖任何保留策略配置，没有清理配置的时间分区表同样纳入预创建。

### 4.2 自动识别时间语义（`time_kind`）

沿用现有自动推断逻辑：

- 表达式含 `TO_DAYS(` → `to_days`；
- 表达式含 `UNIX_TIMESTAMP(` → `epoch_seconds`；
- 单列日期/时间类型列 → `datetime`；
- 单列整型列按边界字面量长度：13 位 `epoch_millis`、10 位 `epoch_seconds`、8 位 `yyyymmdd`；
- 无法识别（多列 RANGE COLUMNS、非时间列、未知表达式等）→ 该表 `skipped` 并记录原因，不影响其他表。

### 4.3 自动识别分区粒度

取最后两个非 `MAXVALUE` 分区的上界 `a`、`b`（按 `APP_TIMEZONE` 日历计算）：

| 条件 | 粒度 |
| --- | --- |
| `a.AddDate(0,0,1) == b` | 日 `day` |
| `a.AddDate(0,0,7) == b` | 周 `week` |
| `a.AddDate(0,1,0) == b` | 月 `month` |
| `a.AddDate(0,12,0) == b` | 年 `year` |

- 有界分区不足 2 个或间隔无法匹配 → `skipped`；
- 新增年粒度支持：步进 `AddDate(0,12*n,0)`、命名支持 4 位年份（如 `p2027`），沿用与已有分区一致的按上界/下界命名及边界格式；原日/周（8 位）、月（6 位）规则不变。

### 4.4 目标日期语义与 SQL 生成

- 目标日期 `T` 表示“分区覆盖包含 `T` 当天”：从最后一个有界分区上界开始按该表粒度向后递进，生成缺失分区，直到最后一个分区的上界 `> T`（即 `>= T+1 天 00:00:00`）。
- 已覆盖到目标日期 → `noop`。
- 无 `MAXVALUE` 分区：`ALTER TABLE ... ADD PARTITION (...)`。
- 存在尾部 `MAXVALUE` 分区：沿用现有逻辑——
  - 为空且 TiDB >= v7.0：`ALTER TABLE ... REORGANIZE PARTITION pmax INTO (新增分区..., pmax)`；
  - 有数据：`skipped`（需人工处理，避免重写数据）；
  - TiDB 版本不支持或探测失败：`skipped`；
  - MAXVALUE 空性探测失败：该表 `skipped`。
- 单表所有新增分组合并在一条 DDL 中，由后端基于元数据生成并校验标识符；前端不提交任意 SQL。
- 不设分区数量上限，时间跨度多大就生成多少分区（由客户自行控制目标日期）。

## 5. 数据模型

### 5.1 新增 `partition_precreate_plan`

| 字段 | 说明 |
| --- | --- |
| `id` / `plan_no` | 自增 ID；计划编号 `PCP+时间+随机后缀` |
| `trigger_type` | 固定 `manual` |
| `status` | `pending_confirm/executing/success/partial/failed/expired/canceled/noop` |
| `target_date` | 目标日期（确认时沿用，不随当前时间变化） |
| `selected_schemas_json` | 用户现场勾选的 schema 列表 |
| `snapshot_hash` | 所有条目规范化快照哈希，用于确认时校验 |
| `operator` / `created_at` | 生成人/时间 |
| `confirmed_by` / `confirmed_at` / `finished_at` | 确认人/确认时间/完成时间 |
| `error` | 失败/过期原因 |

### 5.2 新增 `partition_precreate_item`

| 字段 | 说明 |
| --- | --- |
| `id` / `plan_id` | 主键与所属计划 |
| `table_schema` / `table_name` | 表 |
| `partition_method` | `RANGE` / `RANGE COLUMNS` |
| `time_kind` / `partition_interval` | 识别结果 |
| `target_date` | 目标日期 |
| `base_upper_bound` | 参照的现有最大有界上界 |
| `partition_count` / `partitions_json` | 新增分区数量与列表（名称/上下界） |
| `sql_text` | 生成的 DDL |
| `status` | `pending/noop/skipped/success/failed` |
| `note` / `error` / `duration_ms` | 说明、错误、耗时 |

### 5.3 既有表变更与迁移

- `partition_retention_config`：预建两列废弃不再读写（列暂时保留便于回滚），清理配置接口忽略旧字段、UI 移除。
- `execution_log`：新增 `plan_type VARCHAR(16) DEFAULT 'drop'`（`drop` / `precreate`）及索引 `(plan_type, plan_id)`。
- `audit_log`、`cluster_lock`：结构不变。
- 新增 `migrations/upgrade_v1.1.0_to_v1.2.0.sql`：创建两张新表、为 `execution_log` 加列加索引、将存量 `pending_confirm` 且含 `action='add'` 的删除计划置 `expired` 并把条目置 `skipped`、记录迁移审计；同步更新 `schema.sql`。

## 6. 接口设计

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| GET | `/api/precreate/schemas` | viewer | 返回可选 schema 列表及候选时间分区表数量（不返回表级明细） |
| GET | `/api/precreate/schemas/{schema}/tables` | viewer | 延迟加载单个 schema 下各 RANGE 分区表的类型与规则（展开库时调用） |
| POST | `/api/precreate/plans/preview` | operator | 入参 `{"schemas":[...],"target_date":"2027-06-01"}`，生成待确认计划 |
| GET | `/api/precreate/plans` | viewer | 预创建计划列表 |
| GET | `/api/precreate/plans/{id}` | viewer | 计划详情（含条目） |
| POST | `/api/precreate/plans/{id}/confirm` | operator | 人工确认并执行 |
| POST | `/api/precreate/plans/{id}/cancel` | operator | 取消待确认计划 |
| GET | `/api/precreate/plans/{id}/logs` | viewer | 计划执行日志 |

- 校验：`schemas` 非空、去重、均为合法非系统 schema；`target_date` 格式正确且晚于今天。
- 既有 `/api/configs` 忽略并移除预建字段；`/api/logs` 支持 `plan_type` 筛选；删除计划接口只返回删除计划。
- 确认执行：获取 `cluster_ddl` 锁 → 使用计划保存的目标日期重新读取元数据并重新规划 → 与 `snapshot_hash` 比对，不一致则计划置 `expired` 拒绝执行 → 一致则顺序执行各 `pending` 项，单项失败不中断其他表，最终汇总 `success/partial/failed`；逐项写执行日志。

## 7. 审计与日志

- **审计日志** `audit_log`（`precreate_*` 动作）：`precreate_create_plan`（记录所选 schema、目标日期、表数/待执行/跳过统计）、`precreate_cancel_plan`、`precreate_execute_rejected`（元数据变化或复核不通过）、`precreate_execute_plan`（成功/失败数、最终状态）、`migration_precreate_split`。
- **执行日志** `execution_log`：每张表一条，`plan_type='precreate'`、`plan_id`、`item_id`、`trigger_type='manual'`、表名、SQL、状态、影响分区数、错误、耗时、时间。
- **应用日志**：preview 统计、skipped 原因、逐表执行 SQL 与结果、计划过期/取消/拒绝等，使用现有结构化日志，不记录敏感信息。
- 人工审核：仅 `operator` / `admin` 可生成、确认、取消；`viewer` 只读；无任何自动执行路径。

## 8. 边界与错误处理

| 场景 | 处理 |
| --- | --- |
| 所选库下无时间分区表 | 计划无条目，`noop`，仍记录审计 |
| HASH / LIST 分区表 | 发现阶段忽略 |
| 无法识别时间语义/粒度、分区不足 2 个、边界非单调、多列 RANGE COLUMNS | 该表 `skipped` 并写明原因，不影响其他表 |
| 已覆盖目标日期 | `noop` |
| MAXVALUE 有数据 / TiDB 版本不支持 REORGANIZE / 探测失败 | 该表 `skipped` |
| 预览后、确认前元数据变化 | 计划 `expired`，拒绝执行，需重新生成 |
| 并发确认或与清理执行冲突 | `cluster_ddl` 锁互斥 |
| 部分表执行失败 | 其余继续，计划 `partial`/`failed`，失败原因落条目与日志，可重新生成补齐 |
| 目标日期不合法（早于明天/格式错误） | 接口 400 拒绝 |
| 历史遗留含 add 项的待确认清理计划 | 升级脚本置 `expired`/`skipped`，确认接口兜底拒绝 |

## 9. 实施与验证

实施顺序：迁移脚本 → 模型/存储 → schema 与时间分区表发现 → 预创建规划器（含年粒度、无数量上限）→ 预创建服务与删除流程解耦 → API/RBAC → 独立页面与日志页适配 → 文档更新（README / USER_MANUAL / DEPLOYMENT）。

验证重点：

- 规划器单测：日/周/月/年自动识别、目标日期覆盖语义、各类边界格式、ADD 与空 MAXVALUE 的 REORGANIZE、命名规则（4/6/8 位）、跳过原因；
- 服务/接口测试：schema 过滤、默认全选由页面呈现、取消部分库只处理所选库、无清理配置表也纳入、HASH/LIST 忽略、确认快照校验、部分失败、权限控制、审计与执行日志落库；
- 回归：清理定时任务与手工清理计划只产生 drop 项；旧配置预建字段不生效；存量旧计划升级处理正确；
- 端到端：页面选库输入 `2027-06-01` 生成计划 → 审阅 → 确认执行 → 再次生成相同日期全部 `noop`，日志/审计完整可查。
