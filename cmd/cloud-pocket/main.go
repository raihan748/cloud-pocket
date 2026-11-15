package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"cloud-pocket/pkg/auth"
	"cloud-pocket/pkg/logger"
	"cloud-pocket/pkg/s3"
	"cloud-pocket/pkg/storage"
)

const (
	Version   = "v1.0.0"
	BannerStr = `
   ___ _                 _      ____             _        _   
  / __\ | ___  _   _  __| |    |  _ \ ___   ____| | _____| |_ 
 / /  | |/ _ \| | | |/ _` + "`" + ` |____| |_) / _ \ / ___| |/ / _ \ __|
/ /___| | (_) | |_| | (_| |____|  __/ (_) | (___|   <  __/ |_ 
\____/|_|\___/ \__,_|\__,_|    |_|   \___/ \____|_|\_\___|\__|
      Ultra-Lightweight Local S3 REST API Server & Mock
`
)

func main() {
	port := flag.Int("port", 9000, "Port for the S3 server to listen on")
	host := flag.String("host", "0.0.0.0", "Host address to bind")
	dataDir := flag.String("dir", "./data", "Directory to persist buckets and objects")
	enableAuth := flag.Bool("auth", false, "Enable AWS SigV4 authentication enforcement")
	accessKey := flag.String("access-key", "pocket-access-key", "AWS SigV4 Access Key ID")
	secretKey := flag.String("secret-key", "pocket-secret-key", "AWS SigV4 Secret Access Key")
	region := flag.String("region", "us-east-1", "AWS Region")
	showVersion := flag.Bool("version", false, "Print version information and exit")

	flag.Parse()

	if *showVersion {
		fmt.Printf("cloud-pocket %s (Go 1.26)\n", Version)
		return
	}

	fmt.Print(logger.ColorCyan + BannerStr + logger.ColorReset)

	absDir, err := filepath.Abs(*dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error resolving data directory: %v\n", err)
		os.Exit(1)
	}

	engine, err := storage.NewDiskEngine(absDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error initializing storage engine: %v\n", err)
		os.Exit(1)
	}

	var authValidator *auth.Validator
	if *enableAuth {
		authValidator = auth.NewValidator(true, *accessKey, *secretKey, *region)
	}

	s3Handler := s3.NewHandler(engine, authValidator)
	loggedHandler := logger.Middleware(s3Handler, os.Stdout)

	addr := fmt.Sprintf("%s:%d", *host, *port)
	server := &http.Server{
		Addr:           addr,
		Handler:        loggedHandler,
		ReadTimeout:    30 * time.Second,
		WriteTimeout:   30 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}

	fmt.Printf("%s==> Server Configuration%s\n", logger.ColorBold, logger.ColorReset)
	fmt.Printf("  • %-18s: %s%s%s (Go 1.26)\n", "Version", logger.ColorGreen, Version, logger.ColorReset)
	fmt.Printf("  • %-18s: %shttp://%s%s\n", "Listening Endpoint", logger.ColorCyan, addr, logger.ColorReset)
	fmt.Printf("  • %-18s: %s\n", "Data Storage", absDir)
	if *enableAuth {
		fmt.Printf("  • %-18s: %sEnforced (SigV4)%s (Key: %s, Region: %s)\n", "Authentication", logger.ColorYellow, logger.ColorReset, *accessKey, *region)
	} else {
		fmt.Printf("  • %-18s: %sDisabled (Anonymous / Open Mode)%s\n", "Authentication", logger.ColorGreen, logger.ColorReset)
	}
	fmt.Printf("  • %-18s: %s<15MB RAM%s\n", "Memory Target", logger.ColorMagenta, logger.ColorReset)
	fmt.Println()
	fmt.Printf("%s[Ready]%s Awaiting incoming S3 REST requests...\n", logger.ColorGreen, logger.ColorReset)

	serverErrors := make(chan error, 1)
	go func() {
		serverErrors <- server.ListenAndServe()
	}()

	shutdownSig := make(chan os.Signal, 1)
	signal.Notify(shutdownSig, os.Interrupt, syscall.SIGTERM)

	select {
	case err := <-serverErrors:
		if err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "Server error: %v\n", err)
			os.Exit(1)
		}
	case sig := <-shutdownSig:
		fmt.Printf("\n%s[Shutdown]%s Received signal %v, gracefully shutting down server...\n", logger.ColorYellow, logger.ColorReset, sig)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if err := server.Shutdown(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "Graceful shutdown failed: %v\n", err)
			_ = server.Close()
		}
		fmt.Printf("%s[Shutdown]%s Server stopped cleanly.\n", logger.ColorGreen, logger.ColorReset)
	}
}
