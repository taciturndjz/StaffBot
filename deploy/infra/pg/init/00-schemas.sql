-- 每服务一个 role + 同名 schema：跨服务读写由 DB 权限拒绝（AGENTS §5.2 / §11）。
-- 只在新卷首次启动时执行；已有 pgdata 卷需 make clean 后重建。
-- 前缀与 AGENTS §5.4 一致：im cp rt cap trg。
CREATE ROLE im LOGIN PASSWORD 'im';
CREATE ROLE cp LOGIN PASSWORD 'cp';
CREATE ROLE rt LOGIN PASSWORD 'rt';
CREATE ROLE cap LOGIN PASSWORD 'cap';
CREATE ROLE trg LOGIN PASSWORD 'trg';

CREATE SCHEMA im AUTHORIZATION im;
CREATE SCHEMA cp AUTHORIZATION cp;
CREATE SCHEMA rt AUTHORIZATION rt;
CREATE SCHEMA cap AUTHORIZATION cap;
CREATE SCHEMA trg AUTHORIZATION trg;

-- 不许在 public 里建表，避免默认 schema 变成共享面
REVOKE ALL ON SCHEMA public FROM PUBLIC;

-- pgvector：知识切片向量检索（W3.1）。
-- 装在独立 schema ext（public 已对 PUBLIC 回收，且各服务 search_path 各不相同），
-- 用 ALTER ROLE 把 ext 放进各服务 search_path，SQL 里就能直接写 vector(N)。
CREATE SCHEMA IF NOT EXISTS ext;
CREATE EXTENSION IF NOT EXISTS vector SCHEMA ext;
GRANT USAGE ON SCHEMA ext TO cp, rt, im, cap, trg;
ALTER ROLE cp  SET search_path = cp,  ext, public;
ALTER ROLE rt  SET search_path = rt,  ext, public;
ALTER ROLE im  SET search_path = im,  ext, public;
ALTER ROLE cap SET search_path = cap, ext, public;
ALTER ROLE trg SET search_path = trg, ext, public;
