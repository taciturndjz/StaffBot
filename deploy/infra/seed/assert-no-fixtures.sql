-- 断言：跑完 e2e 并 clean-fixtures 后，库里不应残留任何回归夹具。
-- 用途：`make e2e` 末尾自动执行；夹具清理规则一旦漏项（历史上漏了 v-* 渠道 / e2e-* MCP / 孤儿记忆与审批单），这里会直接失败。
BEGIN;

DO $$
DECLARE
  n_ch   int; n_mcp int; n_mem int; n_ap int; n_team int;
BEGIN
  SELECT count(*) INTO n_ch FROM im.channel
   WHERE provider_tenant_id LIKE 'a-%' OR provider_tenant_id LIKE 'c-%' OR provider_tenant_id LIKE 'v-%';
  SELECT count(*) INTO n_mcp FROM cap.mcp_server WHERE name LIKE 'e2e-%';
  SELECT count(*) INTO n_mem FROM rt.user_memory m
   WHERE NOT EXISTS (SELECT 1 FROM cp.employee e WHERE e.id = m.agent_id);
  SELECT count(*) INTO n_ap FROM cp.approval_request a
   WHERE NOT ( (a.target_type = 'employee' AND EXISTS (SELECT 1 FROM cp.employee e WHERE e.id = a.target_id))
            OR (a.target_type <> 'employee' AND EXISTS (SELECT 1 FROM im.channel c WHERE c.id = a.target_id)) );
  SELECT count(*) INTO n_team FROM cp.team WHERE name = '删除测试团队';

  IF n_ch + n_mcp + n_mem + n_ap + n_team > 0 THEN
    RAISE EXCEPTION '回归夹具残留: channels=% mcp=% orphan_memory=% orphan_approval=% team=%',
      n_ch, n_mcp, n_mem, n_ap, n_team;
  END IF;
END $$;

COMMIT;
