# trigger-svc 独立镜像：构建上下文 = 仓库根，但只拷入 go.mod + contracts + kit + 本服务。
# syntax=docker/dockerfile:1
FROM golang:1.26-alpine AS build
WORKDIR /src
ENV GOPROXY=https://goproxy.cn,direct GOSUMDB=off
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY contracts ./contracts
COPY kit ./kit
COPY services/trigger-svc ./services/trigger-svc
COPY services/trigger-svc/config.yaml /config.yaml
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/svc ./services/trigger-svc/cmd

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/svc /svc
USER 65532:65532
ENTRYPOINT ["/svc"]
