# control-plane 独立镜像：构建上下文 = 仓库根，但只拷入 go.mod + contracts + kit + 本服务。
# syntax=docker/dockerfile:1
FROM golang:1.26-alpine AS build
WORKDIR /src
ENV GOPROXY=https://goproxy.cn,direct GOSUMDB=off
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY contracts ./contracts
COPY kit ./kit
COPY services/control-plane ./services/control-plane
COPY services/control-plane/config.yaml /config.yaml
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build mkdir -p /out/objects && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/svc ./services/control-plane/cmd

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/svc /svc
# 对象存储目录必须在镜像里就存在且归属运行用户：命名卷首次挂载会沿用镜像路径的属主，
# 缺了这一步非 root 进程会 permission denied（对外表现是「附件保存失败」503）。
COPY --from=build --chown=65532:65532 /out/objects /var/lib/staffbot/objects
USER 65532:65532
ENTRYPOINT ["/svc"]
