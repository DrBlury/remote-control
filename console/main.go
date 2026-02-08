package main

import (
	"flag"
	"log"
	"os"
)

func main() {
	apiURL := flag.String("api-url", envOrDefault("CONTROL_PLANE_API_URL", "localhost:8443"), "control plane gRPC endpoint")
	flag.Parse()

	app := NewApp(*apiURL)
	if err := runConsoleApp(app); err != nil {
		log.Printf("console startup failed: %v", err)
		os.Exit(1)
	}
}

func envOrDefault(name, fallback string) string {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	return value
}
