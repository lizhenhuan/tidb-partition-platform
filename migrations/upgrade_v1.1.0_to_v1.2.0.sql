-- v1.1.0 -> v1.2.0 控制面表结构升级（一次性人工执行）
-- 新版本将“分区预创建”从“分区删除”中拆分，新增独立预创建计划表，
-- 并为 execution_log 增加 plan_type 以区分清理日志与预创建日志。
-- 平台启动时也会自动建新表并按需补列；本脚本用于人工升级与审计留痕。

CREATE TABLE IF NOT EXISTS partition_admin.partition_precreate_plan (
  id BIGINT PRIMARY KEY AUTO_INCREMENT,
  plan_no VARCHAR(64) NOT NULL,
  trigger_type VARCHAR(16) NOT NULL DEFAULT 'manual',
  status VARCHAR(24) NOT NULL DEFAULT 'pending_confirm',
  target_date DATE NOT NULL,
  selected_schemas_json LONGTEXT,
  snapshot_hash VARCHAR(64) NOT NULL DEFAULT '',
  operator VARCHAR(64) NOT NULL DEFAULT '',
  created_at DATETIME NOT NULL,
  confirmed_by VARCHAR(64) NOT NULL DEFAULT '',
  confirmed_at DATETIME NULL,
  finished_at DATETIME NULL,
  error TEXT,
  UNIQUE KEY uk_plan_no (plan_no),
  KEY idx_created_at (created_at),
  KEY idx_status (status)
);

CREATE TABLE IF NOT EXISTS partition_admin.partition_precreate_item (
  id BIGINT PRIMARY KEY AUTO_INCREMENT,
  plan_id BIGINT NOT NULL,
  table_schema VARCHAR(64) NOT NULL,
  table_name VARCHAR(64) NOT NULL,
  partition_method VARCHAR(32) NOT NULL DEFAULT '',
  time_kind VARCHAR(32) NOT NULL DEFAULT '',
  partition_interval VARCHAR(16) NOT NULL DEFAULT '',
  target_date DATE NOT NULL,
  base_upper_bound VARCHAR(64) NOT NULL DEFAULT '',
  partition_count INT NOT NULL DEFAULT 0,
  partitions_json LONGTEXT,
  sql_text TEXT,
  status VARCHAR(24) NOT NULL DEFAULT 'pending',
  note VARCHAR(512) NOT NULL DEFAULT '',
  error TEXT,
  duration_ms BIGINT NOT NULL DEFAULT 0,
  KEY idx_plan_id (plan_id)
);

-- 若 execution_log 已包含 plan_type 列，请跳过该语句
ALTER TABLE partition_admin.execution_log ADD COLUMN plan_type VARCHAR(16) NOT NULL DEFAULT 'drop';
ALTER TABLE partition_admin.execution_log ADD KEY idx_plan_type_plan (plan_type, plan_id);

-- 存量“待确认且包含旧版预建(add)项”的清理计划不能再执行，统一置为失效，条目置为跳过
UPDATE partition_admin.partition_drop_item
SET status = 'skipped', sql_text = '', partitions_json = '[]', partition_count = 0,
    note = '预创建分区已拆分至独立页面，请重新生成清理计划'
WHERE action = 'add' AND plan_id IN (
  SELECT id FROM partition_admin.partition_drop_plan WHERE status = 'pending_confirm'
);

UPDATE partition_admin.partition_drop_plan
SET status = 'expired', error = '预创建分区已拆分至独立页面，请重新生成清理计划'
WHERE status = 'pending_confirm' AND id IN (
  SELECT plan_id FROM partition_admin.partition_drop_item WHERE action = 'add'
);

INSERT INTO partition_admin.audit_log (actor, action, target, detail, created_at)
SELECT 'system', 'migration_precreate_split', 'v1.2.0', 'split precreate plan tables and expire legacy pending add plans', NOW()
FROM DUAL
WHERE NOT EXISTS (
  SELECT 1 FROM partition_admin.audit_log WHERE action = 'migration_precreate_split'
);
