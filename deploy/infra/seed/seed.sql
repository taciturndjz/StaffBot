-- 幂等 seed：默认租户 + 三层内置角色 + 3 个演示账号 + 默认模型路由。
-- 用法：make seed（psql -v ON_ERROR_STOP=1）；重复执行无副作用。
-- 三层角色：enterprise_admin（企业管理员）/ admin（团队管理员 Leader）/ member（普通成员）。
BEGIN;

-- ---------- 角色：三级固定矩阵（与 domain.PermissionsForRoles 保持一致） ----------
INSERT INTO cp.role (id, tenant_id, name, is_builtin, permission_keys) VALUES
  ('01930000-0000-7000-8000-000000000020','01930000-0000-7000-8000-000000000001','enterprise_admin',true,
   '{employee.use,employee.create,employee.edit,employee.delete,run.view_own,employee.publish,employee.channel_bind,acl.manage,employee.share_team,approval.decide,workspace.employee_govern,member.manage,run.view_all,run.inspect,employee.share_org,channel.manage,workspace.audit_view,workspace.role_manage}'),
  ('01930000-0000-7000-8000-000000000021','01930000-0000-7000-8000-000000000001','admin',true,
   '{employee.use,employee.create,employee.edit,employee.delete,run.view_own,employee.publish,employee.channel_bind,acl.manage,employee.share_team,approval.decide,workspace.employee_govern,member.manage,run.view_all,run.inspect}'),
  ('01930000-0000-7000-8000-000000000023','01930000-0000-7000-8000-000000000001','member',true,
   '{employee.use,employee.create,employee.edit,employee.delete,run.view_own}')
ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, permission_keys = EXCLUDED.permission_keys;

-- ---------- 演示账号邮箱腾挪（只匹配历史邮箱，重复执行无副作用） ----------
UPDATE cp.member SET email = 'legacy-owner@staffbot.dev'
 WHERE id = '01930000-0000-7000-8000-000000000010' AND email = 'owner@staffbot.dev';
UPDATE cp.member SET email = 'legacy-admin@staffbot.dev'
 WHERE id = '01930000-0000-7000-8000-000000000011' AND email = 'admin@staffbot.dev';

-- 历史 creator 账号（012）下线：先摘角色再删账号
DELETE FROM cp.member_role WHERE member_id = '01930000-0000-7000-8000-000000000012';
DELETE FROM cp.member WHERE id = '01930000-0000-7000-8000-000000000012';

-- ---------- 3 个初始账号（密码用 bcrypt；仅在为空或仍是旧演示哈希时回填） ----------
INSERT INTO cp.member (id, tenant_id, email, display_name, dept_ids, acl_subjects, perm_epoch, status, password_hash, manager_id, avatar_url, team_name)
VALUES
  ('01930000-0000-7000-8000-000000000010','01930000-0000-7000-8000-000000000001','admin@staffbot.dev','演示管理员',
   '{PLATFORM}','{dept:PLATFORM,user:enterprise-admin}',1,'active',
   '$2a$10$Y8cQLqvJLwD0/kKjlqZK5uzhm24DOZCUqAURnj0kSDmerB47xXX/.', NULL, 'preset:graphite', '平台管理')
ON CONFLICT (id) DO UPDATE SET
  email = EXCLUDED.email,
  display_name = EXCLUDED.display_name,
  dept_ids = EXCLUDED.dept_ids,
  acl_subjects = EXCLUDED.acl_subjects,
  avatar_url = CASE WHEN cp.member.avatar_url = '' THEN EXCLUDED.avatar_url ELSE cp.member.avatar_url END,
  team_name = CASE WHEN cp.member.team_name = '' THEN EXCLUDED.team_name ELSE cp.member.team_name END,
  status = 'active',
  manager_id = NULL,
  password_hash = CASE
    WHEN cp.member.password_hash IN ('',
      '$2a$10$c75/OakLxcW8huXH589P2.Rb830g1.hZre83/UCWQT5JINQp.Ykja',
      '$2a$10$LRe/s7jh89fpTzOo2Es3Gul3aASr9bF4IN7JGfSLooD2VwlRmwwP6',
      '$2a$10$cyXTCE84gBF1eHEJfkv/rO0nleLJ6Iw50xCFb6AmcQKaP49p6zSOO',
      '$2a$10$Io0bOwvOEe3FFHTf1A9A7u9YhGOmry7KSyEKjPlPa3OJG.ztWaDnS')
    THEN EXCLUDED.password_hash ELSE cp.member.password_hash END;

INSERT INTO cp.member (id, tenant_id, email, display_name, dept_ids, acl_subjects, perm_epoch, status, password_hash, manager_id, avatar_url, team_name)
VALUES
  ('01930000-0000-7000-8000-000000000011','01930000-0000-7000-8000-000000000001','leader@staffbot.dev','演示组长',
   '{PLATFORM}','{dept:PLATFORM,user:team-leader}',1,'active',
   '$2a$10$HfEjMo.o5WnFUxV8ivd9wOxispRk5awpLOwWO4pWKD0rBOx6SCnqu',
   '01930000-0000-7000-8000-000000000010', 'preset:indigo', '研发一组')
ON CONFLICT (id) DO UPDATE SET
  email = EXCLUDED.email,
  display_name = EXCLUDED.display_name,
  dept_ids = EXCLUDED.dept_ids,
  acl_subjects = EXCLUDED.acl_subjects,
  avatar_url = CASE WHEN cp.member.avatar_url = '' THEN EXCLUDED.avatar_url ELSE cp.member.avatar_url END,
  team_name = CASE WHEN cp.member.team_name = '' THEN EXCLUDED.team_name ELSE cp.member.team_name END,
  status = 'active',
  manager_id = EXCLUDED.manager_id,
  password_hash = CASE
    WHEN cp.member.password_hash IN ('',
      '$2a$10$c75/OakLxcW8huXH589P2.Rb830g1.hZre83/UCWQT5JINQp.Ykja',
      '$2a$10$LRe/s7jh89fpTzOo2Es3Gul3aASr9bF4IN7JGfSLooD2VwlRmwwP6',
      '$2a$10$cyXTCE84gBF1eHEJfkv/rO0nleLJ6Iw50xCFb6AmcQKaP49p6zSOO',
      '$2a$10$Io0bOwvOEe3FFHTf1A9A7u9YhGOmry7KSyEKjPlPa3OJG.ztWaDnS')
    THEN EXCLUDED.password_hash ELSE cp.member.password_hash END;

INSERT INTO cp.member (id, tenant_id, email, display_name, dept_ids, acl_subjects, perm_epoch, status, password_hash, manager_id, avatar_url, team_name)
VALUES
  ('01930000-0000-7000-8000-000000000013','01930000-0000-7000-8000-000000000001','member@staffbot.dev','演示成员',
   '{CORE}','{proj:CORE,user:member}',1,'active',
   '$2a$10$A1kq9cU2vd65t2kYzPW8WOoRJqOiQHjr/kYREr2EWiZjGN7hY5Lki',
   '01930000-0000-7000-8000-000000000011', 'preset:emerald', '研发一组')
ON CONFLICT (id) DO UPDATE SET
  email = EXCLUDED.email,
  display_name = EXCLUDED.display_name,
  dept_ids = EXCLUDED.dept_ids,
  acl_subjects = EXCLUDED.acl_subjects,
  avatar_url = CASE WHEN cp.member.avatar_url = '' THEN EXCLUDED.avatar_url ELSE cp.member.avatar_url END,
  team_name = CASE WHEN cp.member.team_name = '' THEN EXCLUDED.team_name ELSE cp.member.team_name END,
  status = 'active',
  manager_id = EXCLUDED.manager_id,
  password_hash = CASE
    WHEN cp.member.password_hash IN ('',
      '$2a$10$c75/OakLxcW8huXH589P2.Rb830g1.hZre83/UCWQT5JINQp.Ykja',
      '$2a$10$LRe/s7jh89fpTzOo2Es3Gul3aASR9bF4IN7JGfSLooD2VwlRmwwP6',
      '$2a$10$cyXTCE84gBF1eHEJfkv/rO0nleLJ6Iw50xCFb6AmcQKaP49p6zSOO',
      '$2a$10$Io0bOwvOEe3FFHTf1A9A7u9YhGOmry7KSyEKjPlPa3OJG.ztWaDnS')
    THEN EXCLUDED.password_hash ELSE cp.member.password_hash END;

-- ---------- 团队字典（扁平一层；成员归属以 member.team_name 为准） ----------
INSERT INTO cp.team (id, tenant_id, name, description, leader_id) VALUES
  ('01930000-0000-7000-8000-000000000040','01930000-0000-7000-8000-000000000001','平台管理','企业管理员与平台团队',
   '01930000-0000-7000-8000-000000000010'),
  ('01930000-0000-7000-8000-000000000041','01930000-0000-7000-8000-000000000001','研发一组','产品研发一组',
   '01930000-0000-7000-8000-000000000011'),
  ('01930000-0000-7000-8000-000000000042','01930000-0000-7000-8000-000000000001','研发二组','产品研发二组', NULL)
ON CONFLICT (tenant_id, name) DO UPDATE SET
  description = EXCLUDED.description,
  leader_id = COALESCE(cp.team.leader_id, EXCLUDED.leader_id);

-- ---------- 单角色模型：三账号各绑唯一角色 ----------
DELETE FROM cp.member_role
 WHERE member_id IN ('01930000-0000-7000-8000-000000000010',
                     '01930000-0000-7000-8000-000000000011',
                     '01930000-0000-7000-8000-000000000013');

INSERT INTO cp.member_role (tenant_id, member_id, role_id) VALUES
  ('01930000-0000-7000-8000-000000000001','01930000-0000-7000-8000-000000000010','01930000-0000-7000-8000-000000000020'),
  ('01930000-0000-7000-8000-000000000001','01930000-0000-7000-8000-000000000011','01930000-0000-7000-8000-000000000021'),
  ('01930000-0000-7000-8000-000000000001','01930000-0000-7000-8000-000000000013','01930000-0000-7000-8000-000000000023')
ON CONFLICT DO NOTHING;

INSERT INTO cp.model_route (id, tenant_id, name, strategy, config) VALUES
  ('01930000-0000-7000-8000-000000000030','01930000-0000-7000-8000-000000000001','default-chat','primary_fallback',
   '{"primary":{"provider":"stub","model":"staffbot-local"},"fallback":{"provider":"stub","model":"staffbot-local"}}')
ON CONFLICT (id) DO NOTHING;

COMMIT;
