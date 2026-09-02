package main

import (
	"context"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"strings"
	"time"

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
	// Which model every agent talks to. There is no default: the chosen model
	// is a deployment decision, and a silent fallback would mean a deploy that
	// looks fine while running something nobody picked.
	if os.Getenv("AGENT_MODEL") == "" {
		log.Fatal("AGENT_MODEL environment variable is required (e.g. deepseek-ai/DeepSeek-V4-Flash-0731)")
	}

	// Signup and forgot-password send mail through Resend; same reasoning.
	// The key can only be checked by calling Resend, so it is presence-only;
	// the sender address is parsed here since a malformed one would otherwise
	// surface as a 500 on the first signup.
	if os.Getenv("RESEND_API_KEY") == "" {
		log.Fatal("RESEND_API_KEY environment variable is required")
	}
	from := os.Getenv("RESEND_FROM")
	if from == "" {
		log.Fatal("RESEND_FROM environment variable is required")
	}
	if _, err := mail.ParseAddress(from); err != nil {
		log.Fatalf("RESEND_FROM is not a valid email address (want `addr` or `Name <addr>`): %v", err)
	}
	// Inbound email webhooks are signed with Resend's Svix secret, distinct
	// from the sending API key. Presence-only: it is only consumable against a
	// received webhook, so validating it means calling Resend.
	if os.Getenv("RESEND_WEBHOOK_SECRET") == "" {
		log.Fatal("RESEND_WEBHOOK_SECRET environment variable is required")
	}
	// The domain Resend delivers inbound mail to; each script's address is
	// {token}@<this>. It must be a bare host (no scheme, no '@', no path) or
	// every composed address is malformed.
	inboundDomain := os.Getenv("INBOUND_EMAIL_DOMAIN")
	if inboundDomain == "" {
		log.Fatal("INBOUND_EMAIL_DOMAIN environment variable is required (e.g. in.sharats.me)")
	}
	if strings.ContainsAny(inboundDomain, "@/") {
		log.Fatalf("INBOUND_EMAIL_DOMAIN must be a bare host like in.sharats.me, got %q", inboundDomain)
	}
	// Emailed links are built from BASE_URL, never from the request's Host
	// header (which anyone hitting the public forgot endpoint controls). It
	// has to be an absolute http(s) origin or every emailed link is broken.
	baseURL := os.Getenv("BASE_URL")
	if baseURL == "" {
		log.Fatal("BASE_URL environment variable is required")
	}
	if u, err := url.Parse(baseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		log.Fatalf("BASE_URL must be an absolute http(s) origin like https://dashql.example.com, got %q", baseURL)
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
	httpServer := &http.Server{
		Addr:    addr,
		Handler: srv,
		// A client must finish sending headers and body promptly; a
		// half-open connection is not allowed to hold a goroutine forever.
		// There is deliberately no WriteTimeout: an agent chat turn can
		// legitimately take minutes to answer.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	if err := httpServer.ListenAndServe(); err != nil {
		log.Fatalf("Server failed: %v", err)
	}
}
