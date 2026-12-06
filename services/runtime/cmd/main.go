package main

import (
	"log"
	"os"

	"staffbot/kit/bootstrap"
	"staffbot/services/runtime"
)

func main() {
	if bootstrap.IsHealthcheck() {
		if err := bootstrap.Probe(runtimesvc.Port); err != nil {
			os.Exit(1)
		}
		return
	}
	cfg, err := runtimesvc.LoadConfig()
	if err != nil {
		log.Printf("config: %v", err)
		os.Exit(1)
	}
	if err := runtimesvc.Start(cfg); err != nil {
		log.Printf("start: %v", err)
		os.Exit(1)
	}
	mux := runtimesvc.Routes()
	if err := bootstrap.Serve(bootstrap.Options{
		Name: runtimesvc.Name, HTTPPort: cfg.HTTPPort, GRPCPort: cfg.GRPCPort,
	}, mux); err != nil {
		os.Exit(1)
	}
}
