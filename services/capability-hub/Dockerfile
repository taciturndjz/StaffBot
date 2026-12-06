# capability-hub 独立镜像：构建上下文 = 仓库根，但只拷入 go.mod + contracts + kit + 本服务。
# syntax=docker/dockerfile:1
FROM golang:1.26-alpine AS build
WORKDIR /src
ENV GOPROXY=https://goproxy.cn,direct GOSUMDB=off
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY contracts ./contracts
COPY kit ./kit
COPY services/capability-hub ./services/capability-hub
COPY services/capability-hub/config.yaml /config.yaml
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build mkdir -p /out/objects && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/svc ./services/capability-hub/cmd

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/svc /svc
# 对象存储目录（命名卷首次挂载沿用镜像属主；本服务以 root 运行，只要目录存在即可）。
COPY --from=build /out/objects /var/lib/staffbot/objects
# 以 root 运行：本服务需要打开 /var/run/docker.sock（它是 root:root 0660，
# 非 root 一律 permission denied）。这是能力平面固有的信任代价，已在设计篇 §6 记录；
# 真正的隔离边界在**被创建出来的沙箱容器**（断网/只读根/非 root/cap-drop），不在本进程。
USER 0:0
ENTRYPOINT ["/svc"]
