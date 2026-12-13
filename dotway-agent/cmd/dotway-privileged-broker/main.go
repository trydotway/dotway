package main

import (
	"log"

	"dotway.dev/agent/internal/broker"
)

func main() {
	cfg, ok, err := broker.ServerConfig()
	if err != nil {
		log.Fatal(err)
	}
	if !ok {
		log.Fatal("Dotway privileged broker environment/configuration is not configured")
	}
	server, err := broker.NewServer(cfg)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("Dotway privileged broker endpoint=%s", cfg.Endpoint)
	log.Fatal(server.Serve())
}
