package main

import (
	"context"
	"log"
	"os"
	"time"

	"staffbot/kit/bootstrap"
	"staffbot/services/trigger-svc"
)

func main() {
	if bootstrap.IsHealthcheck() {
		if err := bootstrap.Probe(triggersvc.Port); err != nil {
			os.Exit(1)
		}
		return
	}
	cfg, err := triggersvc.LoadConfig()
	if err != nil {
		log.Printf("config: %v", err)
		os.Exit(1)
	}
	ctx := context.Background()
	svc, err := triggersvc.NewService(ctx, cfg.Postgres.DSN, cfg.Internal)
	if err != nil {
		log.Printf("wiring: %v", err)
		os.Exit(1)
	}
	svc.RuntimeAddr = cfg.Peers.Runtime
	svc.Sched.Log = svc.Log
	svc.Sched.Run = svc.SubmitRun
	svc.Sched.Tick = 0 // 默认 1 分钟
	svc.Sched.MaxCatchup = cfg.Scheduler.MaxCatchup
	svc.Sched.MaxRetries = cfg.Scheduler.MaxRetries
	svc.Sched.RetryBase = time.Duration(cfg.Scheduler.RetryBaseSec) * time.Second
	svc.Sched.RetryCap = time.Duration(cfg.Scheduler.RetryCapSec) * time.Second
	if cfg.Enabled {
		go svc.Sched.Start(ctx)
	}
	if err := bootstrap.Serve(bootstrap.Options{
		Name: triggersvc.Name, HTTPPort: cfg.HTTPPort, GRPCPort: cfg.GRPCPort,
	}, triggersvc.Routes(svc)); err != nil {
		os.Exit(1)
	}
}
