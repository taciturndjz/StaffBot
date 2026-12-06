package main

import (
	"log"
	"os"

	"staffbot/kit/bootstrap"
	"staffbot/services/capability-hub"
)

func main() {
	if bootstrap.IsHealthcheck() {
		if err := bootstrap.Probe(caphub.Port); err != nil {
			os.Exit(1)
		}
		return
	}
	cfg, err := caphub.LoadConfig()
	if err != nil {
		log.Printf("config: %v", err)
		os.Exit(1)
	}
	mux, err := caphub.Start(cfg)
	if err != nil {
		log.Printf("start: %v", err)
		os.Exit(1)
	}
	if err := bootstrap.Serve(bootstrap.Options{
		Name: caphub.Name, HTTPPort: cfg.HTTPPort, GRPCPort: cfg.GRPCPort,
	}, mux); err != nil {
		os.Exit(1)
	}
}
