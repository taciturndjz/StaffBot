package main

import (
	"log"
	"os"

	"staffbot/kit/bootstrap"
	"staffbot/services/control-plane"
)

func main() {
	if bootstrap.IsHealthcheck() {
		if err := bootstrap.Probe(controlplane.Port); err != nil {
			os.Exit(1)
		}
		return
	}
	cfg, err := controlplane.LoadConfig()
	if err != nil {
		log.Printf("config: %v", err)
		os.Exit(1)
	}
	mux, err := controlplane.Start(cfg)
	if err != nil {
		log.Printf("start: %v", err)
		os.Exit(1)
	}
	if err := bootstrap.Serve(bootstrap.Options{
		Name: controlplane.Name, HTTPPort: cfg.HTTPPort, GRPCPort: cfg.GRPCPort,
	}, mux); err != nil {
		os.Exit(1)
	}
}
