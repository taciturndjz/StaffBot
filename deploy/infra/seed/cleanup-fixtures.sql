-- 清理回归夹具：`e2e-*` Agent 与 `a-*` / `c-*` 渠道（e2e/main.go 的命名约定）。
-- 只删夹具，不触碰正常业务数据；幂等，可反复执行。
-- 用法：make clean-fixtures
BEGIN;

CREATE TEMP TABLE fx_emp ON COMMIT DROP AS
  SELECT id FROM cp.employee WHERE name LIKE 'e2e-%' OR name LIKE 'bench-%';

CREATE TEMP TABLE fx_run ON COMMIT DROP AS
  SELECT id FROM rt.run WHERE employee_id IN (SELECT id FROM fx_emp);

CREATE TEMP TABLE fx_ch ON COMMIT DROP AS
  SELECT id FROM im.channel
   WHERE provider_tenant_id LIKE 'a-%' OR provider_tenant_id LIKE 'c-%'
      OR provider_tenant_id LIKE 'v-%';   -- 通用 Webhook 夹具用 v-<ts>

-- runtime：按 run 与 employee 清理（无外键，顺序无强制要求）
DELETE FROM rt.outbox WHERE sharding_key IN (SELECT id::text FROM fx_run);
DELETE FROM rt.run_event WHERE run_id IN (SELECT id FROM fx_run);
DELETE FROM rt.run_checkpoint WHERE run_id IN (SELECT id FROM fx_run);
DELETE FROM rt.pending_approval WHERE run_id IN (SELECT id FROM fx_run);
DELETE FROM rt.run WHERE id IN (SELECT id FROM fx_run);
DELETE FROM rt.conversation WHERE employee_id IN (SELECT id FROM fx_emp);
DELETE FROM rt.user_memory WHERE agent_id IN (SELECT id FROM fx_emp);
-- 兜底：Agent 已删但记忆还在（历史夹具的 owner 早被删掉，fx_emp 已查不到）
DELETE FROM rt.user_memory m WHERE NOT EXISTS (SELECT 1 FROM cp.employee e WHERE e.id = m.agent_id);

-- 外部工具夹具（e2e/main.go 建的 e2e-demo）
DELETE FROM cap.mcp_server WHERE name LIKE 'e2e-%';

-- 定时任务夹具（e2e-* 标题）
DELETE FROM trg.trigger_log WHERE source_id IN (SELECT id FROM trg.schedule WHERE title LIKE 'e2e-%');
DELETE FROM trg.schedule WHERE title LIKE 'e2e-%';

-- control-plane：绑定、版本、申请单、资源 ACL，最后删 Agent 本体
DELETE FROM cp.channel_binding WHERE employee_id IN (SELECT id FROM fx_emp);
DELETE FROM cp.employee_version WHERE employee_id IN (SELECT id FROM fx_emp);
DELETE FROM cp.approval_request WHERE target_type = 'employee' AND target_id IN (SELECT id FROM fx_emp);
DELETE FROM cp.resource_acl WHERE resource_type = 'employee' AND resource_id IN (SELECT id FROM fx_emp);
DELETE FROM cp.employee WHERE id IN (SELECT id FROM fx_emp);

-- im-gateway：渠道派生数据后删渠道（先清控制面里对着这些渠道的绑定）
DELETE FROM cp.channel_binding WHERE channel_id IN (SELECT id FROM fx_ch);
DELETE FROM im.run_route WHERE channel_id IN (SELECT id FROM fx_ch);
DELETE FROM im.message_ref WHERE channel_id IN (SELECT id FROM fx_ch);
DELETE FROM im.chat_session WHERE channel_id IN (SELECT id FROM fx_ch);
DELETE FROM im.binding WHERE channel_id IN (SELECT id FROM fx_ch);
DELETE FROM im.dedup WHERE channel_id IN (SELECT id FROM fx_ch);
DELETE FROM im.channel WHERE id IN (SELECT id FROM fx_ch);

-- 集成测试夹具：TestDeleteTeamIsAtomic 自造的成员（测试中途失败会留下 email 为空的行）。
DELETE FROM cp.member_role WHERE member_id IN (SELECT id FROM cp.member WHERE COALESCE(email,'') = '' AND display_name = '删除测试成员');
DELETE FROM cp.member WHERE COALESCE(email,'') = '' AND display_name = '删除测试成员';

-- 兜底：目标已不存在的审批单（历史上先删 Agent/渠道会留下孤儿行，会在审批中心显示为无主记录）
DELETE FROM cp.approval_request a
 WHERE NOT ( (a.target_type = 'employee' AND EXISTS (SELECT 1 FROM cp.employee e WHERE e.id = a.target_id))
           OR (a.target_type <> 'employee' AND EXISTS (SELECT 1 FROM im.channel c WHERE c.id = a.target_id)) );

-- 兜底：清掉指向已不存在渠道的绑定（历史上先删渠道会留下孤儿行）
DELETE FROM cp.channel_binding b
 WHERE NOT EXISTS (SELECT 1 FROM im.channel c WHERE c.id = b.channel_id);

COMMIT;
