package main

import (
	"context"
	"log"
	"net/http"
	"os"

	"dashql/internal/db"
	"dashql/internal/server"
	"dashql/migrations"
)

func main() {
	dbURL := os.Getenv("DB_URL")
	if dbURL == "" {
		log.Fatal("DB_URL environment variable is required")
	}

	// The agent chat proxies to DeepInfra; refuse to boot without its key so a
	// misconfigured deploy fails loudly here instead of on the first chat.
	if os.Getenv("DEEPINFRA_API_KEY") == "" {
		log.Fatal("DEEPINFRA_API_KEY environment variable is required")
	}

	// Signup and forgot-password send mail through Resend; same reasoning.
	if os.Getenv("RESEND_API_KEY") == "" {
		log.Fatal("RESEND_API_KEY environment variable is required")
	}
	if os.Getenv("RESEND_FROM") == "" {
		log.Fatal("RESEND_FROM environment variable is required")
	}
	// Emailed links are built from BASE_URL, never from the request's Host
	// header (which anyone hitting the public forgot endpoint controls).
	if os.Getenv("BASE_URL") == "" {
		log.Fatal("BASE_URL environment variable is required")
	}

	database, err := db.Connect(dbURL)
	if err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}
	defer database.Close()

	if err := migrations.Run(database); err != nil {
		log.Fatalf("Failed to run migrations: %v", err)
	}

	srv := server.New(database)

	// Fire scheduled scripts for as long as the process lives.
	go srv.RunScheduler(context.Background())

	// Bind to $PORT when set, defaulting to :7050 for local dev via `make dev`.
	port := os.Getenv("PORT")
	if port == "" {
		port = "7050"
	}
	addr := ":" + port
	log.Printf("Server listening on http://localhost%s", addr)
	if err := http.ListenAndServe(addr, srv); err != nil {
		log.Fatalf("Server failed: %v", err)
	}
}
