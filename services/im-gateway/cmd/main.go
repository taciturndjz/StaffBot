package main

import (
	"log"
	"os"

	"staffbot/kit/bootstrap"
	"staffbot/services/im-gateway"
)

func main() {
	if bootstrap.IsHealthcheck() {
		if err := bootstrap.Probe(imgateway.Port); err != nil {
			os.Exit(1)
		}
		return
	}
	cfg, err := imgateway.LoadConfig()
	if err != nil {
		log.Printf("config: %v", err)
		os.Exit(1)
	}
	mux, err := imgateway.Start(cfg)
	if err != nil {
		log.Printf("start: %v", err)
		os.Exit(1)
	}
	if err := bootstrap.Serve(bootstrap.Options{
		Name: imgateway.Name, HTTPPort: cfg.HTTPPort, GRPCPort: cfg.GRPCPort,
	}, mux); err != nil {
		os.Exit(1)
	}
}
