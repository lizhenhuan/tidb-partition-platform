-- v1.0.0 -> v1.1.0 控制面表结构升级（一次性人工执行）
-- 适用于 v1.0.0 已部署环境；平台启动时也会自动检测 information_schema 并按需补列。
-- 若目标表已包含对应列，请跳过对应语句，避免重复执行报错。

ALTER TABLE partition_admin.partition_retention_config ADD COLUMN precreate_interval VARCHAR(16) NOT NULL DEFAULT '';
ALTER TABLE partition_admin.partition_retention_config ADD COLUMN precreate_ahead INT NOT NULL DEFAULT 0;
ALTER TABLE partition_admin.partition_drop_item ADD COLUMN action VARCHAR(16) NOT NULL DEFAULT 'drop';
