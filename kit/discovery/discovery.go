// Package discovery 只做一件事：建带 trace 拦截器的静态 gRPC 连接。
//
// 服务寻址交给 compose/K8s 的 DNS（单机与容器内都是 127.0.0.1 / 服务名），
// 不再引 Consul。traceparent 注入必须装在这里：漏一个调用点就会在 trace 里断一截。
package discovery

import (
	"errors"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"staffbot/kit/otelkit"
)

// DialGRPC 建立到 addr 的 gRPC 连接。addr 为空视为装配错误（fail-closed）。
func DialGRPC(addr string) (*grpc.ClientConn, error) {
	if addr == "" {
		return nil, errors.New("discovery: gRPC 地址为空")
	}
	return grpc.NewClient(addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(otelkit.UnaryClientInterceptor()),
		grpc.WithStreamInterceptor(otelkit.StreamClientInterceptor()),
	)
}
