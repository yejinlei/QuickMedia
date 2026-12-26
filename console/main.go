package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/yejinlei/quickmedia/console/api"
	"github.com/yejinlei/quickmedia/console/store"
)

func main() {
	httpAddr := flag.String("http", ":8090", "Console HTTP listen address")
	dbDriver := flag.String("db-driver", "sqlite", "Database driver: sqlite (pure Go) or mysql (MySQL 8 / TiDB / MariaDB)")
	dbDSN := flag.String("db-dsn", "./qm-console.db", "Database DSN (file path for sqlite, user:pass@tcp(host:4000)/db for mysql/tidb)")
	jwtSecret := flag.String("jwt-secret", "quickmedia-console-secret-change-me", "JWT signing secret")
	defaultNode := flag.String("default-node", "http://127.0.0.1:8080", "Initial QuickMedia node endpoint if node list is empty")
	adminPass := flag.String("admin-pass", "admin123", "Initial admin password if admin user does not exist")
	llmURL := flag.String("llm-url", "", "Optional OpenAI-compatible LLM chat/completions URL for AI Agent")
	llmKey := flag.String("llm-key", "", "Optional LLM API key for AI Agent")
	llmModel := flag.String("llm-model", "gpt-4o-mini", "LLM model name for AI Agent")
	flag.Parse()

	st, err := store.Open(store.Driver(*dbDriver), *dbDSN)
	if err != nil {
		log.Fatalf("open database (%s): %v", *dbDriver, err)
	}
	defer st.Close()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	// Seed default admin user if missing
	if _, err := st.GetUserByUsername(ctx, "admin"); err != nil {
		if _, err := st.CreateUser(ctx, "admin", api.HashPassword(*adminPass), "admin"); err == nil {
			log.Printf("created default admin user (username=admin)")
		}
	}
	// Seed default local QuickMedia node if empty
	if nodes, err := st.ListNodes(ctx); err == nil && len(nodes) == 0 && *defaultNode != "" {
		_ = st.CreateNode(ctx, &store.Node{
			Name:     "local-node-1",
			Endpoint: *defaultNode,
			Region:   "local",
			Enabled:  true,
		})
	}

	srv := api.NewServer(st, *jwtSecret, api.AgentConfig{
		LLMURL:   *llmURL,
		LLMKey:   *llmKey,
		LLMModel: *llmModel,
	})
	srv.StartCollector(ctx, 10*time.Second)

	httpSrv := &http.Server{
		Addr:              *httpAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("QuickMedia Console listening on http://127.0.0.1%s (db=%s)", *httpAddr, st.Driver())
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("http server: %v", err)
		}
	}()

	<-ctx.Done()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	_ = httpSrv.Shutdown(shutdownCtx)
}
