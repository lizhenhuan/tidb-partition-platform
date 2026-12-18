#!/usr/bin/env python3
"""TiDB 多版本兼容性矩阵测试（预建分区 + 清理 + 升级）。

依赖：tiup（已安装对应版本 tidb 组件）、python3 + pymysql、两个平台二进制：
  OLD_BIN：v1.0.0（升级前）平台二进制，用于初始化旧版控制面表
  NEW_BIN：当前版本平台二进制

用法：
  OLD_BIN=/tmp/pp_old NEW_BIN=/tmp/pp_new python3 scripts/compat_matrix.py v7.1.6 v7.5.8 v8.1.2 v8.5.8

每个版本使用 unistore 模式启动单个 tidb-server（无需 PD/TiKV），依次验证：
  1. v1.0.0 控制面表 → 新版本启动自动补列；重复启动幂等
  2. 预览：日/周/月粒度，datetime / epoch 秒 / epoch 毫秒 / YYYYMMDD / TO_DAYS 边界，
     ADD PARTITION、REORGANIZE 拆分空 MAXVALUE、MAXVALUE 有数据跳过、清理过期分区
  3. 确认执行后核对 information_schema 中的分区，再次预览预建项应为 noop
  4. 预览后、确认前元数据变化：清理项变化 → 整单失效；仅预建项变化 → 只跳过预建项
结果输出为 JSON（stdout 最后一行）和人类可读的检查列表。
"""
import json
import os
import subprocess
import sys
import time
import urllib.request
import http.cookiejar
from datetime import datetime, timedelta, timezone

import pymysql

TZ = timezone(timedelta(hours=8))  # Asia/Shanghai
OLD_BIN = os.environ.get("OLD_BIN", "/tmp/pp_old")
NEW_BIN = os.environ.get("NEW_BIN", "/tmp/pp_new")
TIUP_HOME = os.path.expanduser(os.environ.get("TIUP_HOME", "~/.tiup"))


def month_add(d, n):
    y, m = d.year + (d.month - 1 + n) // 12, (d.month - 1 + n) % 12 + 1
    return d.replace(year=y, month=m, day=1)


def to_days(d):
    return (d.date() - datetime(1970, 1, 1).date()).days + 719528


class Http:
    def __init__(self, base):
        self.base = base
        self.op = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))

    def call(self, method, path, body=None):
        data = json.dumps(body).encode() if body is not None else None
        req = urllib.request.Request(self.base + path, data=data, method=method,
                                     headers={"Content-Type": "application/json"})
        try:
            with self.op.open(req, timeout=60) as r:
                return r.status, json.loads(r.read() or b"{}")
        except urllib.error.HTTPError as e:
            return e.code, json.loads(e.read() or b"{}")


def wait_http(url, timeout=30):
    end = time.time() + timeout
    while time.time() < end:
        try:
            with urllib.request.urlopen(url, timeout=2) as r:
                if r.status == 200:
                    return True
        except Exception:
            time.sleep(0.5)
    return False


def run_version(ver, idx):
    old_tidb = ver.startswith("v6.") or ver.startswith("v5.")  # < v7.0 不支持 REORGANIZE PARTITION
    port, status, app = 15000 + idx, 15100 + idx, 15200 + idx
    work = f"/tmp/compat/{ver}"
    subprocess.run(["rm", "-rf", work])
    os.makedirs(work)
    checks = []

    def check(name, ok, detail=""):
        checks.append({"check": name, "ok": bool(ok), "detail": detail})

    server = f"{TIUP_HOME}/components/tidb/{ver}/tidb-server"
    tidb = subprocess.Popen([server, "-store=unistore", f"-path={work}/data", "-P", str(port), "-status", str(status)],
                            stdout=open(f"{work}/tidb.log", "w"), stderr=subprocess.STDOUT)
    procs = [tidb]
    try:
        if not wait_http(f"http://127.0.0.1:{status}/status", 60):
            check("tidb 启动", False)
            return checks
        db = pymysql.connect(host="127.0.0.1", port=port, user="root", autocommit=True)
        c = db.cursor()
        c.execute("SELECT VERSION()")
        verline = c.fetchone()[0]
        c.execute("SHOW GLOBAL VARIABLES LIKE '%reorg%partition%'")
        check("tidb 启动", True, verline + " vars=" + json.dumps(c.fetchall()))

        dsn = f"root:@tcp(127.0.0.1:{port})/?parseTime=true&loc=Asia%2FShanghai"
        env = dict(os.environ, TIDB_DSN=dsn, ADDR=f"127.0.0.1:{app}", SESSION_SECRET="compat")

        def start(binary, log):
            p = subprocess.Popen([binary], env=env, stdout=open(f"{work}/{log}", "w"), stderr=subprocess.STDOUT)
            procs.append(p)
            ok = wait_http(f"http://127.0.0.1:{app}/api/health", 30)
            return p, ok

        def stop(p):
            p.terminate()
            p.wait(10)

        # 1. 旧版本初始化控制面表
        p, ok = start(OLD_BIN, "old.log")
        stop(p)
        c.execute("SHOW COLUMNS FROM partition_admin.partition_drop_item")
        cols = [r[0] for r in c.fetchall()]
        check("v1.0.0 初始化控制面表", ok and "action" not in cols)

        # 业务表（以当前时间为基准动态生成）
        now = datetime.now(TZ).replace(tzinfo=None)
        today = now.replace(hour=0, minute=0, second=0, microsecond=0)
        c.execute("DROP DATABASE IF EXISTS e2e")
        c.execute("CREATE DATABASE e2e")
        ddl = []
        # 日分区 datetime，无 MAXVALUE：清理 + ADD
        parts = ",".join(f"PARTITION p{(today + timedelta(d)).strftime('%Y%m%d')} VALUES LESS THAN ('{(today + timedelta(d + 1)).strftime('%Y-%m-%d')}')"
                         for d in range(-10, 2))
        ddl.append(f"CREATE TABLE e2e.d_day (id BIGINT, created_at DATETIME) PARTITION BY RANGE COLUMNS(created_at) ({parts})")
        # 月分区 datetime + 空 MAXVALUE：REORGANIZE
        m0 = month_add(today, 0)
        parts = ",".join(f"PARTITION p{month_add(m0, k).strftime('%Y%m')} VALUES LESS THAN ('{month_add(m0, k + 1).strftime('%Y-%m-%d %H:%M:%S')}')" for k in range(-2, 1))
        ddl.append(f"CREATE TABLE e2e.m_month (id BIGINT, created_at DATETIME) PARTITION BY RANGE COLUMNS(created_at) ({parts}, PARTITION pmax VALUES LESS THAN (MAXVALUE))")
        # 月分区 epoch 秒 + 空 MAXVALUE
        ep = lambda d: int(d.replace(tzinfo=TZ).timestamp())
        parts = ",".join(f"PARTITION p{month_add(m0, k).strftime('%Y%m')} VALUES LESS THAN ({ep(month_add(m0, k + 1))})" for k in range(-1, 1))
        ddl.append(f"CREATE TABLE e2e.e_sec (id BIGINT, ts BIGINT) PARTITION BY RANGE (ts) ({parts}, PARTITION pmax VALUES LESS THAN MAXVALUE)")
        # 日分区 epoch 毫秒，无 MAXVALUE
        parts = ",".join(f"PARTITION p{(today + timedelta(d)).strftime('%Y%m%d')} VALUES LESS THAN ({ep(today + timedelta(d + 1)) * 1000})" for d in range(-2, 1))
        ddl.append(f"CREATE TABLE e2e.e_ms (id BIGINT, ts BIGINT) PARTITION BY RANGE (ts) ({parts})")
        # 日分区 YYYYMMDD 整数，按上界命名
        parts = ",".join(f"PARTITION p{(today + timedelta(d + 1)).strftime('%Y%m%d')} VALUES LESS THAN ({(today + timedelta(d + 1)).strftime('%Y%m%d')})" for d in range(-2, 1))
        ddl.append(f"CREATE TABLE e2e.y_ymd (id BIGINT, dt INT) PARTITION BY RANGE (dt) ({parts})")
        # 周分区 TO_DAYS
        w0 = today - timedelta(days=today.weekday())
        parts = ",".join(f"PARTITION w{(w0 + timedelta(7 * k)).strftime('%Y%m%d')} VALUES LESS THAN ({to_days(w0 + timedelta(7 * (k + 1)))})" for k in range(-2, 1))
        ddl.append(f"CREATE TABLE e2e.w_week (id BIGINT, d DATE) PARTITION BY RANGE (TO_DAYS(d)) ({parts})")
        # MAXVALUE 有数据：跳过
        parts = ",".join(f"PARTITION p{(today + timedelta(d)).strftime('%Y%m%d')} VALUES LESS THAN ('{(today + timedelta(d + 1)).strftime('%Y-%m-%d')}')" for d in range(-1, 1))
        ddl.append(f"CREATE TABLE e2e.full_max (id BIGINT, created_at DATETIME) PARTITION BY RANGE COLUMNS(created_at) ({parts}, PARTITION pmax VALUES LESS THAN (MAXVALUE))")
        ddl.append(f"INSERT INTO e2e.full_max VALUES (1, '{(today + timedelta(30)).strftime('%Y-%m-%d')}')")
        ddl.append(f"INSERT INTO e2e.m_month VALUES (1, '{today.strftime('%Y-%m-%d')}')")
        # 元数据变化用例
        parts = ",".join(f"PARTITION p{(today + timedelta(d)).strftime('%Y%m%d')} VALUES LESS THAN ('{(today + timedelta(d + 1)).strftime('%Y-%m-%d')}')" for d in range(-1, 1))
        ddl.append(f"CREATE TABLE e2e.chg_add (id BIGINT, created_at DATETIME) PARTITION BY RANGE COLUMNS(created_at) ({parts})")
        parts = ",".join(f"PARTITION p{(today + timedelta(d)).strftime('%Y%m%d')} VALUES LESS THAN ('{(today + timedelta(d + 1)).strftime('%Y-%m-%d')}')" for d in range(-10, 1))
        ddl.append(f"CREATE TABLE e2e.chg_drop (id BIGINT, created_at DATETIME) PARTITION BY RANGE COLUMNS(created_at) ({parts})")
        # 预建项变化但清理项不变：清理仍应执行，预建项跳过
        parts = ",".join(f"PARTITION p{(today + timedelta(d)).strftime('%Y%m%d')} VALUES LESS THAN ('{(today + timedelta(d + 1)).strftime('%Y-%m-%d')}')" for d in range(-10, 1))
        ddl.append(f"CREATE TABLE e2e.chg_both (id BIGINT, created_at DATETIME) PARTITION BY RANGE COLUMNS(created_at) ({parts})")
        for s in ddl:
            c.execute(s)

        # 2. 新版本启动：自动升级 + 幂等
        p, ok = start(NEW_BIN, "new1.log")
        c.execute("SHOW COLUMNS FROM partition_admin.partition_drop_item")
        cols = [r[0] for r in c.fetchall()]
        c.execute("SHOW COLUMNS FROM partition_admin.partition_retention_config")
        cols2 = [r[0] for r in c.fetchall()]
        check("升级：新版本启动自动补列", ok and "action" in cols and "precreate_interval" in cols2 and "precreate_ahead" in cols2,
              open(f"{work}/new1.log").read()[-300:] if not ok else "")
        stop(p)
        p, ok = start(NEW_BIN, "new2.log")
        check("升级：重复启动幂等", ok and "ERROR" not in open(f"{work}/new2.log").read())

        h = Http(f"http://127.0.0.1:{app}")
        h.call("POST", "/api/login", {"username": "admin", "password": "admin123"})
        cfgs = {
            "d_day": dict(partition_retention_days=3, precreate_interval="auto", precreate_ahead=3),
            "m_month": dict(partition_retention_days=400, precreate_interval="auto", precreate_ahead=2),
            "e_sec": dict(partition_retention_days=400, precreate_interval="month", precreate_ahead=2),
            "e_ms": dict(partition_retention_days=30, precreate_interval="day", precreate_ahead=3, time_kind="epoch_millis"),
            "y_ymd": dict(partition_retention_days=30, precreate_interval="auto", precreate_ahead=2),
            "w_week": dict(partition_retention_days=60, precreate_interval="week", precreate_ahead=2),
            "full_max": dict(partition_retention_days=30, precreate_interval="day", precreate_ahead=3),
        }
        ids = {}
        for t, extra in cfgs.items():
            st, r = h.call("POST", "/api/configs", dict(table_schema="e2e", table_name=t, **extra))
            ids[t] = r.get("id")
            if st != 200:
                check(f"创建配置 {t}", False, str(r))
        st, plan = h.call("POST", "/api/plans/preview", {"config_ids": [ids[t] for t in cfgs]})
        items = {(i["table_name"], i["action"]): i for i in plan.get("items", [])}
        exp = {
            ("d_day", "drop"): "pending", ("d_day", "add"): "pending",
            ("m_month", "add"): "skipped" if old_tidb else "pending", ("e_sec", "add"): "skipped" if old_tidb else "pending",
            ("e_ms", "add"): "pending",
            ("y_ymd", "add"): "pending", ("w_week", "add"): "pending", ("full_max", "add"): "skipped",
        }
        bad = {k: (items.get(k) or {}).get("status") for k, v in exp.items() if (items.get(k) or {}).get("status") != v}
        check("预览：各表生成预期条目", st == 200 and not bad, json.dumps({f"{k[0]}.{k[1]}": v for k, v in bad.items()}, ensure_ascii=False))
        if old_tidb:
            check("预览：TiDB < v7.0 时空 MAXVALUE 跳过并提示", "v7.0" in (items.get(("m_month", "add")) or {}).get("note", ""))
        else:
            check("预览：空 MAXVALUE 使用 REORGANIZE", "REORGANIZE PARTITION `pmax`" in (items.get(("m_month", "add")) or {}).get("sql_text", ""))
        check("预览：MAXVALUE 有数据跳过", "已有数据" in (items.get(("full_max", "add")) or {}).get("note", ""))

        st, done = h.call("POST", f"/api/plans/{plan['id']}/confirm")
        res = {(i["table_name"], i["action"]): (i["status"], i.get("error", "")) for i in done.get("items", [])}
        failed = {f"{k[0]}.{k[1]}": v for k, v in res.items() if v[0] == "failed"}
        check("确认执行：全部 DDL 成功", st == 200 and done.get("status") == "success" and not failed,
              json.dumps(failed, ensure_ascii=False)[:500] or json.dumps(done, ensure_ascii=False)[:300])

        # 核对分区覆盖
        def bounds(t):
            c.execute("SELECT partition_name, partition_description FROM information_schema.partitions "
                      "WHERE table_schema='e2e' AND table_name=%s ORDER BY partition_ordinal_position", (t,))
            return c.fetchall()
        horizon_ok = []
        for t, extra in cfgs.items():
            if t == "full_max":
                continue
            names = [b[0] for b in bounds(t)]
            horizon_ok.append((t, len(names), names[-2 if names[-1] == "pmax" else -1]))
        c.execute("SELECT COUNT(*) FROM e2e.m_month")
        rows_ok = c.fetchone()[0] == 1
        d_day_names = [b[0] for b in bounds("d_day")]
        expired_gone = all(f"p{(today + timedelta(d)).strftime('%Y%m%d')}" not in d_day_names for d in range(-10, -3))
        check("执行结果：过期分区已删除、REORGANIZE 后数据完整", expired_gone and rows_ok,
              json.dumps(horizon_ok, ensure_ascii=False))

        st, plan2 = h.call("POST", "/api/plans/preview", {"config_ids": [ids[t] for t in cfgs]})
        not_noop = [f"{i['table_name']}.{i['action']}={i['status']}" for i in plan2.get("items", [])
                    if i["action"] == "add" and i["table_name"] != "full_max" and i["status"] != "noop"
                    and not (old_tidb and i["table_name"] in ("m_month", "e_sec"))]
        check("再次预览：预建项均为 noop", st == 200 and not not_noop, ",".join(not_noop))

        # 4. 元数据变化
        for t, extra in {"chg_add": dict(partition_retention_days=30, precreate_interval="day", precreate_ahead=2),
                         "chg_drop": dict(partition_retention_days=3),
                         "chg_both": dict(partition_retention_days=3, precreate_interval="day", precreate_ahead=2)}.items():
            st, r = h.call("POST", "/api/configs", dict(table_schema="e2e", table_name=t, **extra))
            ids[t] = r.get("id")
        st, pa = h.call("POST", "/api/plans/preview", {"config_ids": [ids["chg_add"]]})
        c.execute(f"ALTER TABLE e2e.chg_add ADD PARTITION (PARTITION px VALUES LESS THAN ('{(today + timedelta(2)).strftime('%Y-%m-%d')}'))")
        st, r = h.call("POST", f"/api/plans/{pa['id']}/confirm")
        st2, pa2 = h.call("GET", f"/api/plans/{pa['id']}")
        check("元数据变化：仅预建项变化 → 跳过预建、计划失效且不执行", st != 200 and pa2.get("status") == "expired", r.get("error", ""))
        st, pd = h.call("POST", "/api/plans/preview", {"config_ids": [ids["chg_drop"]]})
        drop_item = next(i for i in pd["items"] if i["action"] == "drop")
        c.execute(f"ALTER TABLE e2e.chg_drop DROP PARTITION `{drop_item['partitions'][0]['name']}`")
        st, r = h.call("POST", f"/api/plans/{pd['id']}/confirm")
        check("元数据变化：清理项变化 → 整单失效", st != 200 and "元数据已变化" in r.get("error", ""), r.get("error", ""))
        st, pb = h.call("POST", "/api/plans/preview", {"config_ids": [ids["chg_both"]]})
        c.execute(f"ALTER TABLE e2e.chg_both ADD PARTITION (PARTITION px VALUES LESS THAN ('{(today + timedelta(4)).strftime('%Y-%m-%d')}'))")
        st, r = h.call("POST", f"/api/plans/{pb['id']}/confirm")
        st2, pb2 = h.call("GET", f"/api/plans/{pb['id']}")
        both_items = {(i["action"], i["status"]): i for i in pb2.get("items", [])}
        both_add = both_items.get(("add", "skipped")) or {}
        both_drop = both_items.get(("drop", "success")) or {}
        dropped_old = all(f"p{(today + timedelta(d)).strftime('%Y%m%d')}" not in [b[0] for b in bounds("chg_both")] for d in range(-10, -3))
        check("元数据变化：仅预建项变化 → 跳过预建并清理旧 SQL，清理项照常执行",
              st == 200 and pb2.get("status") == "success" and bool(both_drop) and bool(both_add)
              and both_add.get("sql_text", "") == "" and not both_add.get("partitions") and dropped_old,
              json.dumps({"preview": pb.get("status"), "confirm": r.get("error", "") if st != 200 else "ok",
                          "items": [{"action": i.get("action"), "status": i.get("status"), "sql": i.get("sql_text", "")[:40]}
                                    for i in pb2.get("items", [])]}, ensure_ascii=False)[:500])
        db.close()
    except Exception as e:  # noqa
        check("脚本异常", False, repr(e))
    finally:
        for p in reversed(procs):
            try:
                p.terminate()
                p.wait(10)
            except Exception:
                p.kill()
    return checks


def main():
    versions = sys.argv[1:]
    result = {}
    for i, v in enumerate(versions):
        checks = run_version(v, i)
        result[v] = checks
        ok = all(c["ok"] for c in checks)
        print(f"== {v}: {'PASS' if ok else 'FAIL'}")
        for c in checks:
            print(f"   [{'OK' if c['ok'] else 'NG'}] {c['check']} {c['detail'][:300] if (not c['ok'] or c['check'] == 'tidb 启动') else ''}")
        sys.stdout.flush()
    print(json.dumps(result, ensure_ascii=False))


if __name__ == "__main__":
    main()
