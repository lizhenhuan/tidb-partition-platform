CREATE DATABASE IF NOT EXISTS partition_admin;

CREATE TABLE IF NOT EXISTS partition_admin.platform_user (
  id BIGINT PRIMARY KEY AUTO_INCREMENT,
  username VARCHAR(64) NOT NULL,
  password_hash VARCHAR(255) NOT NULL,
  role VARCHAR(32) NOT NULL DEFAULT 'viewer',
  display_name VARCHAR(64) NOT NULL DEFAULT '',
  enabled TINYINT(1) NOT NULL DEFAULT 1,
  created_at DATETIME NOT NULL,
  updated_at DATETIME NOT NULL,
  UNIQUE KEY uk_username (username)
);

CREATE TABLE IF NOT EXISTS partition_admin.partition_retention_config (
  id BIGINT PRIMARY KEY AUTO_INCREMENT,
  cluster_id VARCHAR(64) NOT NULL DEFAULT 'default',
  table_schema VARCHAR(64) NOT NULL,
  table_name VARCHAR(64) NOT NULL,
  partition_retention_days INT NOT NULL,
  time_kind VARCHAR(32) NOT NULL DEFAULT 'auto',
  enabled TINYINT(1) NOT NULL DEFAULT 1,
  max_drop_per_run INT NOT NULL DEFAULT 100,
  precreate_interval VARCHAR(16) NOT NULL DEFAULT '',
  precreate_ahead INT NOT NULL DEFAULT 0,
  remark VARCHAR(255) NOT NULL DEFAULT '',
  version INT NOT NULL DEFAULT 1,
  created_by VARCHAR(64) NOT NULL DEFAULT '',
  created_at DATETIME NOT NULL,
  updated_by VARCHAR(64) NOT NULL DEFAULT '',
  updated_at DATETIME NOT NULL,
  UNIQUE KEY uk_table (cluster_id, table_schema, table_name)
);

CREATE TABLE IF NOT EXISTS partition_admin.partition_drop_plan (
  id BIGINT PRIMARY KEY AUTO_INCREMENT,
  plan_no VARCHAR(64) NOT NULL,
  trigger_type VARCHAR(16) NOT NULL DEFAULT 'manual',
  mode VARCHAR(16) NOT NULL DEFAULT 'approve',
  status VARCHAR(24) NOT NULL DEFAULT 'pending_confirm',
  snapshot_hash VARCHAR(64) NOT NULL DEFAULT '',
  operator VARCHAR(64) NOT NULL DEFAULT '',
  created_at DATETIME NOT NULL,
  confirmed_at DATETIME NULL,
  finished_at DATETIME NULL,
  error TEXT,
  UNIQUE KEY uk_plan_no (plan_no),
  KEY idx_created_at (created_at)
);

CREATE TABLE IF NOT EXISTS partition_admin.partition_drop_item (
  id BIGINT PRIMARY KEY AUTO_INCREMENT,
  plan_id BIGINT NOT NULL,
  action VARCHAR(16) NOT NULL DEFAULT 'drop',
  table_schema VARCHAR(64) NOT NULL,
  table_name VARCHAR(64) NOT NULL,
  retention_days INT NOT NULL DEFAULT 0,
  cutoff_time DATETIME NULL,
  partition_count INT NOT NULL DEFAULT 0,
  partitions_json LONGTEXT,
  sql_text TEXT,
  status VARCHAR(24) NOT NULL DEFAULT 'pending',
  note VARCHAR(512) NOT NULL DEFAULT '',
  error TEXT,
  duration_ms BIGINT NOT NULL DEFAULT 0,
  KEY idx_plan_id (plan_id)
);

CREATE TABLE IF NOT EXISTS partition_admin.execution_log (
  id BIGINT PRIMARY KEY AUTO_INCREMENT,
  plan_id BIGINT NOT NULL,
  item_id BIGINT NOT NULL DEFAULT 0,
  plan_type VARCHAR(16) NOT NULL DEFAULT 'drop',
  trigger_type VARCHAR(16) NOT NULL DEFAULT 'manual',
  table_schema VARCHAR(64) NOT NULL DEFAULT '',
  table_name VARCHAR(64) NOT NULL DEFAULT '',
  sql_text TEXT,
  status VARCHAR(16) NOT NULL DEFAULT '',
  affected_partitions INT NOT NULL DEFAULT 0,
  error TEXT,
  duration_ms BIGINT NOT NULL DEFAULT 0,
  created_at DATETIME NOT NULL,
  KEY idx_plan_id (plan_id),
  KEY idx_created_at (created_at),
  KEY idx_plan_type_plan (plan_type, plan_id)
);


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

CREATE TABLE IF NOT EXISTS partition_admin.audit_log (
  id BIGINT PRIMARY KEY AUTO_INCREMENT,
  actor VARCHAR(64) NOT NULL DEFAULT '',
  action VARCHAR(64) NOT NULL DEFAULT '',
  target VARCHAR(255) NOT NULL DEFAULT '',
  detail TEXT,
  created_at DATETIME NOT NULL,
  KEY idx_created_at (created_at)
);

CREATE TABLE IF NOT EXISTS partition_admin.schedule_config (
  id INT PRIMARY KEY,
  cron_expr VARCHAR(64) NOT NULL DEFAULT '0 2 * * *',
  timezone VARCHAR(64) NOT NULL DEFAULT 'Asia/Shanghai',
  mode VARCHAR(16) NOT NULL DEFAULT 'approve',
  enabled TINYINT(1) NOT NULL DEFAULT 0,
  updated_by VARCHAR(64) NOT NULL DEFAULT '',
  updated_at DATETIME NULL
);

INSERT IGNORE INTO partition_admin.schedule_config (id, cron_expr, timezone, mode, enabled, updated_by, updated_at)
VALUES (1, '0 2 * * *', 'Asia/Shanghai', 'approve', 0, 'system', NOW());

CREATE TABLE IF NOT EXISTS partition_admin.cluster_lock (
  name VARCHAR(64) PRIMARY KEY,
  owner VARCHAR(128) NOT NULL DEFAULT '',
  expires_at DATETIME NULL
);
