# 沙箱基础镜像（Stage C）：只装只读查询与脚本执行需要的最小工具集。
#
# 安全前提（在 adapters/docker 里硬编码，不可配置）：
#   --read-only 根文件系统 / --network=none / --cap-drop=ALL / no-new-privileges
#   仅 /workspace（命名卷）与 /tmp（tmpfs）可写，非 root（uid=1000）。
#
# 为什么是 Debian slim 而不是 Alpine：Alpine 用 musl，Python 轮子与 rg 的静态包都要另配；
# 镜像大小差 ~40MB，换来「装了就能跑」的确定性。
# syntax=docker/dockerfile:1
FROM debian:bookworm-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      python3 ripgrep jq git ca-certificates \
      coreutils findutils grep sed gawk \
 && rm -rf /var/lib/apt/lists/*

# 非 root 运行；/workspace 由卷挂载，权限在容器创建时保证。
RUN useradd -m -u 1000 sandbox \
 && mkdir -p /workspace /tmp \
 && chown -R sandbox:sandbox /workspace
USER sandbox
WORKDIR /workspace

# 常驻进程：沙箱容器由 docker exec 驱动，主进程只需要「活着」。
CMD ["sleep", "infinity"]
