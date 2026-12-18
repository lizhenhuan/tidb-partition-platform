-- 平台专用 TiDB 账号授权示例（请替换用户名、密码和业务库名后由 DBA 执行）
-- 平台需要的权限：
--   1. partition_admin.*：控制面配置、清理计划、预创建计划、日志、审计、调度、锁、用户表读写；
--      平台启动时自动建新表/补列/建索引需要 CREATE、ALTER（如无这些权限，由 DBA 先执行 schema.sql 及 migrations/ 下升级脚本）
--   2. 每个需要清理或预创建的业务库（schema）：SELECT、ALTER、DROP
--      - 清理：DROP 删除过期分区（ALTER TABLE ... DROP PARTITION）
--      - 预创建：ALTER 执行 ADD PARTITION / REORGANIZE PARTITION；SELECT 读取元数据并检查 MAXVALUE 是否为空
--   3. information_schema：TiDB 会按账号对业务表的权限过滤元数据可见性；如需显式授权可执行 SELECT

-- CREATE USER 'partition_mgr'@'%' IDENTIFIED BY 'ChangeMe_StrongPwd';

-- 控制面库（如平台启动时允许自动建库建表/自动升级表结构，需要 CREATE、ALTER；否则由 DBA 预先用 schema.sql 及升级脚本初始化）
GRANT ALL PRIVILEGES ON `partition_admin`.* TO 'partition_mgr'@'%';

-- 需要清理或预创建的业务库：按实际需要逐个授权（示例：db1 ~ db4；预创建页面会扫描已授权库的分区表）
GRANT SELECT, ALTER, DROP ON `db1`.* TO 'partition_mgr'@'%';
GRANT SELECT, ALTER, DROP ON `db2`.* TO 'partition_mgr'@'%';
GRANT SELECT, ALTER, DROP ON `db3`.* TO 'partition_mgr'@'%';
GRANT SELECT, ALTER, DROP ON `db4`.* TO 'partition_mgr'@'%';

-- 可选：显式授予 information_schema 查询权限（TiDB 支持）
GRANT SELECT ON `information_schema`.* TO 'partition_mgr'@'%';

-- FLUSH PRIVILEGES;
